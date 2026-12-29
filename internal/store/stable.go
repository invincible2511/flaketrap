package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
)

const actionEnded = "quarantine-ended"

// endedDetail is what the audit event keeps of an entry that is gone.
type endedDetail struct {
	Owner  string `json:"owner,omitempty"`
	Reason string `json:"reason,omitempty"`
	Runs   int    `json:"runs"`
}

// EndStable takes tests out of quarantine that have been stable for long
// enough, and returns how many. Tests to skip stay: they are not meant to
// run.
func (s *Store) EndStable(ctx context.Context, cfg score.Config, now time.Time) (int, error) {
	ended := 0
	err := s.tx(ctx, func(tx *transaction) error {
		ended = 0
		type entry struct {
			testID, created int64
			detail          endedDetail
		}
		lock := ""
		if s.db.postgres {
			// Someone may change an entry while its runs are counted.
			lock = " FOR UPDATE OF q"
		}
		rows, err := tx.QueryContext(ctx, `SELECT q.test_id, q.created_at, `+ownerSQL+`, q.reason FROM quarantine q
			JOIN tests t ON t.id = q.test_id
			WHERE q.mode <> ? AND q.created_at <= ? AND (q.expires_at IS NULL OR q.expires_at > ?)
				AND EXISTS (SELECT 1 FROM test_status h WHERE h.test_id = q.test_id AND h.state = 'HEALTHY')
				AND NOT EXISTS (SELECT 1 FROM test_status b WHERE b.test_id = q.test_id AND b.state IN ('FLAKY', 'BROKEN'))
			ORDER BY q.test_id`+lock, ModeSkip, now.Add(-cfg.RecoverAfter).UnixMilli(), now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: end quarantine: %w", err)
		}
		defer rows.Close()
		var entries []entry
		for rows.Next() {
			var e entry
			if err := rows.Scan(&e.testID, &e.created, &e.detail.Owner, &e.detail.Reason); err != nil {
				return fmt.Errorf("store: end quarantine: %w", err)
			}
			entries = append(entries, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store: end quarantine: %w", err)
		}
		rows.Close()
		for _, e := range entries {
			stable := false
			if e.detail.Runs, stable, err = stableRuns(ctx, tx, e.testID, time.UnixMilli(e.created), cfg, now); err != nil {
				return err
			}
			if !stable {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM quarantine WHERE test_id = ?`, e.testID); err != nil {
				return fmt.Errorf("store: end quarantine: %w", err)
			}
			detail, err := json.Marshal(e.detail)
			if err != nil {
				return fmt.Errorf("store: end quarantine: %w", err)
			}
			if err := audit(ctx, tx, now, "auto", actionEnded, e.testID, string(detail)); err != nil {
				return err
			}
			ended++
		}
		return nil
	})
	return ended, err
}

// stableRuns counts the runs a test has passed since it last failed or was
// quarantined, and reports whether they are enough. Every variant that failed
// has to prove itself, so passes on Linux do not hide failures on Windows.
// The count is that of the variant with the most passes: a matrix of four is
// one run, not four.
func stableRuns(ctx context.Context, tx *transaction, testID int64, quarantined time.Time, cfg score.Config, now time.Time) (int, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.variant, ru.started_at, r.failed_attempts FROM results r JOIN runs ru ON ru.id = r.run_id
		WHERE r.test_id = ? AND r.attempts > 0 AND NOT ru.cancelled AND NOT ru.infra_excluded ORDER BY ru.started_at, ru.id`, testID)
	if err != nil {
		return 0, false, fmt.Errorf("store: runs of a quarantined test: %w", err)
	}
	defer rows.Close()
	type tally struct{ runs, failed, untilFailure, clean int }
	variants := map[string]*tally{}
	since := quarantined
	for rows.Next() {
		var (
			variant        string
			started        int64
			failedAttempts int
		)
		if err := rows.Scan(&variant, &started, &failedAttempts); err != nil {
			return 0, false, fmt.Errorf("store: runs of a quarantined test: %w", err)
		}
		v := variants[variant]
		if v == nil {
			v = &tally{}
			variants[variant] = v
		}
		at := time.UnixMilli(started)
		v.runs++
		if failedAttempts > 0 {
			v.failed++
			v.untilFailure, v.clean = v.runs, 0
			if at.After(since) {
				since = at
			}
		} else if at.After(quarantined) {
			v.clean++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, fmt.Errorf("store: runs of a quarantined test: %w", err)
	}
	clean, proven := 0, true
	for _, v := range variants {
		clean = max(clean, v.clean)
		if v.failed > 0 && v.clean < max(cfg.RecoverRuns, runsToTrust(v.failed, v.untilFailure)) {
			proven = false
		}
	}
	return clean, proven && clean >= cfg.RecoverRuns && now.Sub(since) >= cfg.RecoverAfter, nil
}

// runsToTrust returns how many passes in a row it takes to be 95% certain
// that a test that failed in failed of runs runs no longer fails that often.
func runsToTrust(failed, runs int) int {
	if failed == 0 || failed >= runs {
		return 0
	}
	return int(math.Ceil(math.Log(0.05) / math.Log(1-float64(failed)/float64(runs))))
}

// EndedNotices returns the quarantines that EndStable ended at or after
// since, unless something else happened to the test's quarantine later.
func (s *Store) EndedNotices(ctx context.Context, since time.Time) ([]Notice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.test_id, re.name, su.name, t.key, a.at, a.detail
		FROM audit_events a
		JOIN tests t ON t.id = a.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id
		WHERE a.action = ? AND a.at >= ? AND NOT EXISTS (SELECT 1 FROM audit_events b WHERE b.test_id = a.test_id AND b.id > a.id)
		ORDER BY re.name, su.name, t.key, a.id`, actionEnded, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: ended quarantines: %w", err)
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		var (
			n      = Notice{State: score.Healthy}
			at     int64
			raw    string
			detail endedDetail
		)
		if err := rows.Scan(&n.TestID, &n.Repo, &n.Suite, &n.Key, &at, &raw); err != nil {
			return nil, fmt.Errorf("store: scan ended quarantine: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &detail); err != nil {
			return nil, fmt.Errorf("store: ended quarantine: %w", err)
		}
		n.Since, n.Owner, n.Reason = time.UnixMilli(at).UTC(), detail.Owner, detail.Reason
		out = append(out, n)
	}
	return out, rows.Err()
}

// QuarantineEnded returns when EndStable took the test out of quarantine, and
// after how many passed runs. The time is zero if something else happened to
// its quarantine since.
func (s *Store) QuarantineEnded(ctx context.Context, testID int64) (time.Time, int, error) {
	var (
		action, raw string
		at          int64
		detail      endedDetail
	)
	err := s.db.QueryRowContext(ctx, `SELECT action, at, detail FROM audit_events WHERE test_id = ? ORDER BY id DESC LIMIT 1`, testID).
		Scan(&action, &at, &raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && action != actionEnded {
		return time.Time{}, 0, nil
	}
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("store: ended quarantine: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		return time.Time{}, 0, fmt.Errorf("store: ended quarantine: %w", err)
	}
	return time.UnixMilli(at).UTC(), detail.Runs, nil
}
