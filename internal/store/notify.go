package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
)

// Notice is a test whose state or quarantine is worth telling people about.
type Notice struct {
	TestID      int64
	Repo, Suite string
	Key         string
	Variant     string
	State       score.State
	// Since is when State began; zero for ExpiringNotices.
	Since time.Time
	// QuarantinedAt is zero when the test is not quarantined.
	QuarantinedAt time.Time
	Owner         string
	Reason        string
	ExpiresAt     time.Time
}

// StateNotices returns tests that became FLAKY or BROKEN at or after since,
// one per variant, with their quarantine entry if it is still in force.
func (s *Store) StateNotices(ctx context.Context, since, now time.Time) ([]Notice, error) {
	return s.notices(ctx, `SELECT ts.test_id, re.name, su.name, t.key, ts.variant, ts.state, ts.since,
			q.created_at, COALESCE(q.owner, ''), COALESCE(q.reason, ''), q.expires_at
		FROM test_status ts
		JOIN tests t ON t.id = ts.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id
		LEFT JOIN quarantine q ON q.test_id = ts.test_id AND (q.expires_at IS NULL OR q.expires_at > ?)
		WHERE ts.state IN ('FLAKY', 'BROKEN') AND ts.since >= ?
		ORDER BY re.name, su.name, t.key, ts.variant`, now.UnixMilli(), since.UnixMilli())
}

// ExpiringNotices returns quarantine entries that expire after now and no
// later than until, with the worst current state of the test.
func (s *Store) ExpiringNotices(ctx context.Context, now, until time.Time) ([]Notice, error) {
	return s.notices(ctx, `SELECT q.test_id, re.name, su.name, t.key, '',
			COALESCE((SELECT ts.state FROM test_status ts WHERE ts.test_id = q.test_id
				ORDER BY CASE ts.state WHEN 'BROKEN' THEN 0 WHEN 'FLAKY' THEN 1 ELSE 2 END LIMIT 1), ''),
			NULL, q.created_at, q.owner, q.reason, q.expires_at
		FROM quarantine q
		JOIN tests t ON t.id = q.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id
		WHERE q.expires_at > ? AND q.expires_at <= ?
		ORDER BY re.name, su.name, t.key`, now.UnixMilli(), until.UnixMilli())
}

func (s *Store) notices(ctx context.Context, query string, args ...any) ([]Notice, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: notices: %w", err)
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		var (
			n                           Notice
			state                       string
			since, quarantined, expires sql.NullInt64
		)
		if err := rows.Scan(&n.TestID, &n.Repo, &n.Suite, &n.Key, &n.Variant, &state, &since,
			&quarantined, &n.Owner, &n.Reason, &expires); err != nil {
			return nil, fmt.Errorf("store: scan notice: %w", err)
		}
		n.State = score.State(state)
		n.Since = optTime(since)
		n.QuarantinedAt = optTime(quarantined)
		n.ExpiresAt = optTime(expires)
		out = append(out, n)
	}
	return out, rows.Err()
}

// Sent returns which of ids were already delivered to sink.
func (s *Store) Sent(ctx context.Context, sink string, ids []string) (map[string]bool, error) {
	sent := map[string]bool{}
	// Chunked to stay under SQLite's bound-parameter limit.
	for chunk := range slices.Chunk(ids, 500) {
		args := []any{sink}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM notifications_sent WHERE sink = ? AND id IN (?`+
			strings.Repeat(", ?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("store: sent notifications: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("store: scan sent notification: %w", err)
			}
			sent[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("store: sent notifications: %w", err)
		}
	}
	return sent, nil
}

// MarkSent records that ids were delivered to sink.
func (s *Store) MarkSent(ctx context.Context, sink string, ids []string, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notifications_sent (sink, id, sent_at) VALUES (?, ?, ?)
				ON CONFLICT DO NOTHING`, sink, id, now.UnixMilli()); err != nil {
				return fmt.Errorf("store: mark notification sent: %w", err)
			}
		}
		return nil
	})
}

// PruneSent forgets deliveries older than cutoff. Events are only raised for
// recent changes, so an old record can no longer stop a repeat.
func (s *Store) PruneSent(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notifications_sent WHERE sent_at < ?`, cutoff.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: prune notifications: %w", err)
	}
	return res.RowsAffected()
}
