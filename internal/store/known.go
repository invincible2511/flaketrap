package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// maxKnownFailures bounds the flaky errors learned for each test. A test whose
// message is different every time would otherwise add one with each failure.
const maxKnownFailures = 200

const (
	learnedFromEvidence   = "evidence"
	learnedFromQuarantine = "quarantine"
)

// learnEvidence records the errors that the given runs of each test prove to
// be flaky, see score.Flakes.
func (s *Store) learnEvidence(ctx context.Context, flakes map[statusKey]map[string]int) error {
	tests := map[int64]bool{}
	for k := range flakes {
		tests[k.testID] = true
	}
	for ids := range slices.Chunk(slices.Sorted(maps.Keys(tests)), maxRunIDs) {
		found, err := s.flakyErrors(ctx, ids, flakes)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			continue
		}
		err = s.tx(ctx, func(tx *transaction) error {
			for _, id := range slices.Sorted(maps.Keys(found)) {
				if err := learn(ctx, tx, id, slices.Sorted(maps.Keys(found[id])), learnedFromEvidence); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// flakyErrors returns the errors, by test, that flakes proves and that are not
// known yet.
func (s *Store) flakyErrors(ctx context.Context, tests []int64, flakes map[statusKey]map[string]int) (map[int64]map[string]bool, error) {
	in, args := anyOf(s.db.postgres, tests)
	type sample struct{ test, run int64 }
	messages := map[sample]string{}
	samples, err := s.db.QueryContext(ctx, `SELECT test_id, run_id, message FROM failure_samples
		WHERE run_id IS NOT NULL AND test_id `+in+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: messages of flaky errors: %w", err)
	}
	defer samples.Close()
	for samples.Next() {
		var k sample
		var message string
		if err := samples.Scan(&k.test, &k.run, &message); err != nil {
			return nil, fmt.Errorf("store: scan message: %w", err)
		}
		messages[k] = message
	}
	if err := samples.Err(); err != nil {
		return nil, fmt.Errorf("store: read messages: %w", err)
	}

	oldest := int64(math.MaxInt64)
	for _, runs := range flakes {
		for id := range runs {
			if run, err := strconv.ParseInt(id, 10, 64); err == nil {
				oldest = min(oldest, run)
			}
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT f.test_id, f.variant, f.run_id, f.failure_fp FROM failures f
		WHERE f.test_id `+in+` AND f.run_id >= ? AND f.failure_fp <> ''
			AND NOT EXISTS (SELECT 1 FROM known_failures k WHERE k.test_id = f.test_id AND k.failure_fp = f.failure_fp)`, append(args, oldest)...)
	if err != nil {
		return nil, fmt.Errorf("store: flaky errors: %w", err)
	}
	defer rows.Close()
	type seenIn struct {
		statusKey
		fp string
	}
	first := map[seenIn]int{}
	found := map[int64]map[string]bool{}
	for rows.Next() {
		var (
			k   statusKey
			run int64
			fp  string
		)
		if err := rows.Scan(&k.testID, &k.variant, &run, &fp); err != nil {
			return nil, fmt.Errorf("store: scan flaky error: %w", err)
		}
		period, ok := flakes[k][strconv.FormatInt(run, 10)]
		if !ok {
			continue
		}
		fps := junit.Fingerprints(fp)
		// Results of older versions have fingerprints that no longer occur, so
		// the message counts too, where there is one.
		if message := messages[sample{k.testID, run}]; message != "" {
			fps = append(fps, junit.Fingerprint(message))
		}
		for _, fp := range fps {
			if period != score.Proven {
				before, ok := first[seenIn{k, fp}]
				if !ok {
					first[seenIn{k, fp}] = period
				}
				if !ok || before == period {
					continue
				}
			}
			if found[k.testID] == nil {
				found[k.testID] = map[string]bool{}
			}
			found[k.testID][fp] = true
		}
	}
	return found, rows.Err()
}

// learnRecorded makes the latest errors of a test known: the person who
// quarantines it has seen them on the test page.
func learnRecorded(ctx context.Context, tx *transaction, testID int64) error {
	fps := map[string]bool{}
	for _, query := range []string{
		`SELECT failure_fp, message FROM failure_samples WHERE test_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
		// Failures without a message are only here.
		`SELECT failure_fp, '' FROM results WHERE test_id = ? AND failed_attempts > 0 ORDER BY run_id DESC LIMIT ?`,
	} {
		rows, err := tx.QueryContext(ctx, query, testID, samplesPerTest)
		if err != nil {
			return fmt.Errorf("store: recorded errors: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var fp, message string
			if err := rows.Scan(&fp, &message); err != nil {
				return fmt.Errorf("store: scan recorded error: %w", err)
			}
			for _, fp := range junit.Fingerprints(fp) {
				fps[fp] = true
			}
			if message != "" {
				fps[junit.Fingerprint(message)] = true
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store: recorded errors: %w", err)
		}
		rows.Close()
	}
	return learn(ctx, tx, testID, slices.Sorted(maps.Keys(fps)), learnedFromQuarantine)
}

// learn records errors as known from now on. What a person accepted always
// has room; flaky errors stop at the limit.
func learn(ctx context.Context, tx *transaction, testID int64, fps []string, from string) error {
	room := len(fps)
	if from == learnedFromEvidence {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM known_failures WHERE test_id = ?`, testID).Scan(&n); err != nil {
			return fmt.Errorf("store: count known errors: %w", err)
		}
		room = max(0, min(room, maxKnownFailures-n))
	}
	// Runs are stamped with the clock too when they are stored. The time of
	// the scoring pass would be too early: a run may have come in since.
	now := time.Now().UnixMilli()
	for _, fp := range fps[:room] {
		// What a person accepted also covers runs from before.
		if _, err := tx.ExecContext(ctx, `INSERT INTO known_failures (test_id, failure_fp, learned_at, learned_from)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (test_id, failure_fp) DO UPDATE SET learned_from = excluded.learned_from
			WHERE excluded.learned_from = 'quarantine'`, testID, fp, now, from); err != nil {
			return fmt.Errorf("store: learn error: %w", err)
		}
	}
	return nil
}

// knownErrors are the known errors of some tests, by test and fingerprint.
type knownErrors map[int64]map[string]knownError

type knownError struct {
	from string
	at   time.Time
}

// covers reports whether each error in fp was known at a time.
func (k knownErrors) covers(testID int64, fp string, at time.Time) bool {
	fps := junit.Fingerprints(fp)
	for _, fp := range fps {
		e, ok := k[testID][fp]
		if !ok || e.from == learnedFromEvidence && !e.at.Before(at) {
			return false
		}
	}
	return len(fps) > 0
}

// explains reports whether each error in fp shows that a failure of a run
// stored at a time was flaky. Evidence also explains what happened before it.
// Quarantine does not: it accepts the errors on record, real ones too.
func (k knownErrors) explains(testID int64, fp string, at time.Time) bool {
	fps := junit.Fingerprints(fp)
	for _, fp := range fps {
		e, ok := k[testID][fp]
		if !ok || e.from != learnedFromEvidence && !e.at.Before(at) {
			return false
		}
	}
	return len(fps) > 0
}

// proven reports whether each error in fp came and went without a change in
// the code.
func (k knownErrors) proven(testID int64, fp string) bool {
	fps := junit.Fingerprints(fp)
	for _, fp := range fps {
		if k[testID][fp].from != learnedFromEvidence {
			return false
		}
	}
	return len(fps) > 0
}

func (s *Store) knownErrors(ctx context.Context, tests []int64) (knownErrors, error) {
	return readKnownErrors(ctx, s.db, s.db.postgres, tests)
}

// querier is the database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func readKnownErrors(ctx context.Context, db querier, postgres bool, tests []int64) (knownErrors, error) {
	out := knownErrors{}
	for batch := range slices.Chunk(tests, maxRunIDs) {
		if err := addKnownErrors(ctx, db, postgres, out, batch); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func addKnownErrors(ctx context.Context, db querier, postgres bool, out knownErrors, tests []int64) error {
	in, args := anyOf(postgres, tests)
	rows, err := db.QueryContext(ctx, `SELECT test_id, failure_fp, learned_from, learned_at FROM known_failures WHERE test_id `+in, args...)
	if err != nil {
		return fmt.Errorf("store: known errors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, at int64
			fp     string
			e      knownError
		)
		if err := rows.Scan(&id, &fp, &e.from, &at); err != nil {
			return fmt.Errorf("store: scan known error: %w", err)
		}
		e.at = time.UnixMilli(at)
		if out[id] == nil {
			out[id] = map[string]knownError{}
		}
		out[id][fp] = e
	}
	return rows.Err()
}

// fillKnown adds the known errors to the entries that need them.
func (s *Store) fillKnown(ctx context.Context, entries []QuarantineEntry) error {
	var ids []int64
	for _, e := range entries {
		if e.Mode == ModeMuteKnown {
			ids = append(ids, e.TestID)
		}
	}
	known, err := s.knownErrors(ctx, ids)
	if err != nil {
		return err
	}
	for i, e := range entries {
		if e.Mode == ModeMuteKnown {
			entries[i].KnownFailures = slices.Sorted(maps.Keys(known[e.TestID]))
		}
	}
	return nil
}
