package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// SharedError is a problem that makes several FLAKY or BROKEN tests fail, so
// that one fix may help them all.
type SharedError struct {
	ID string `json:"id"`
	// Title is the line that says what went wrong, and Message the whole text
	// of the last failure.
	Title   string `json:"title"`
	Message string `json:"message"`
	// Tests is how many tests failed with it for no reason in the change.
	Tests    int       `json:"tests"`
	LastSeen time.Time `json:"last_seen"`
	// Examples are the tests that failed with it last.
	Examples []ErrorExample `json:"examples"`
}

// ErrorExample is a test that failed with a SharedError.
type ErrorExample struct {
	TestID int64  `json:"test_id"`
	Suite  string `json:"suite"`
	Key    string `json:"key"`
}

// maxExamples bounds SharedError.Examples.
const maxExamples = 3

// errorTests selects the stored failures fs of the tests that a SharedError
// counts. Failures that the change may have caused are left out: a mistake in
// a pull request can break any number of tests in the same way.
var errorTests = ` FROM test_status ts
	JOIN failures f ON f.test_id = ts.test_id AND f.variant = ts.variant AND f.cause <> ''
	JOIN failure_samples fs ON fs.test_id = f.test_id AND fs.run_id = f.run_id
	WHERE ts.state IN ('` + string(score.Flaky) + `', '` + string(score.Broken) + `')`

// SharedErrors lists the problems that at least two tests share, those of the
// most tests first. Empty names match everything.
func (s *Store) SharedErrors(ctx context.Context, repo, suite string, limit int) ([]SharedError, error) {
	where, args := ` AND fs.error_id <> ''`, []any(nil)
	if repo != "" || suite != "" {
		where += ` AND ts.test_id IN (SELECT t.id FROM tests t JOIN suites su ON su.id = t.suite_id JOIN repos re ON re.id = su.repo_id
			WHERE (? = '' OR re.name = ?) AND (? = '' OR su.name = ?))`
		args = append(args, repo, repo, suite, suite)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT fs.error_id, COUNT(DISTINCT fs.test_id), MAX(fs.created_at)`+errorTests+where+`
		GROUP BY fs.error_id HAVING COUNT(DISTINCT fs.test_id) > 1 ORDER BY 2 DESC, 3 DESC, 1 LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: shared errors: %w", err)
	}
	defer rows.Close()
	var out []SharedError
	for rows.Next() {
		var (
			e    SharedError
			last int64
		)
		if err := rows.Scan(&e.ID, &e.Tests, &last); err != nil {
			return nil, fmt.Errorf("store: scan shared error: %w", err)
		}
		e.LastSeen = time.UnixMilli(last).UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: shared errors: %w", err)
	}
	rows.Close()
	for i := range out {
		if err := s.describeError(ctx, &out[i], where, args); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// describeError fills in the message and the examples.
func (s *Store) describeError(ctx context.Context, e *SharedError, where string, args []any) error {
	rows, err := s.db.QueryContext(ctx, `SELECT x.test_id, su.name, t.key, t.name,
			(SELECT m.message FROM failure_samples m WHERE m.id = x.sample)
		FROM (SELECT fs.test_id, MAX(fs.id) AS sample, MAX(fs.created_at) AS last`+errorTests+where+` AND fs.error_id = ?
			GROUP BY fs.test_id ORDER BY 3 DESC, 1 LIMIT ?) x
		JOIN tests t ON t.id = x.test_id JOIN suites su ON su.id = t.suite_id ORDER BY x.last DESC, x.test_id`,
		append(slices.Clone(args), e.ID, maxExamples)...)
	if err != nil {
		return fmt.Errorf("store: error %s: %w", e.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			x             ErrorExample
			name, message string
		)
		if err := rows.Scan(&x.TestID, &x.Suite, &x.Key, &name, &message); err != nil {
			return fmt.Errorf("store: scan error %s: %w", e.ID, err)
		}
		if len(e.Examples) == 0 {
			e.Message, e.Title = message, junit.ErrorTitle(message, name)
		}
		e.Examples = append(e.Examples, x)
	}
	return rows.Err()
}

// testsPerError counts the tests that share each of these problems. The ones
// that only a single test has are left out.
func (s *Store) testsPerError(ctx context.Context, ids []string) (map[string]int, error) {
	out := map[string]int{}
	ids = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(ids))), func(id string) bool { return id == "" })
	if len(ids) == 0 {
		return out, nil
	}
	in, args := anyOf(s.db.postgres, ids)
	rows, err := s.db.QueryContext(ctx, `SELECT fs.error_id, COUNT(DISTINCT fs.test_id)`+errorTests+` AND fs.error_id `+in+`
		GROUP BY fs.error_id HAVING COUNT(DISTINCT fs.test_id) > 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: tests with an error: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("store: scan tests with an error: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// errorIDs returns the error IDs of results that are about to be stored, in
// the same order. It takes a while for many failures, so it runs before the
// transaction. In an outage the tests say nothing about themselves.
func errorIDs(results []junit.Result, outage bool) []string {
	out := make([]string, len(results))
	for i, r := range results {
		if r.FailedAttempts > 0 && r.Message != "" && !outage {
			out[i] = junit.ErrorID(r.Message, r.Name)
		}
	}
	return out
}

// errorBatch is how many messages FindErrorIDs reads at once.
const errorBatch = 500

// FindErrorIDs looks at the failures that an older version stored.
func (s *Store) FindErrorIDs(ctx context.Context) error {
	for {
		ids, errors, err := s.unknownErrors(ctx)
		if err != nil || len(ids) == 0 {
			return err
		}
		err = s.tx(ctx, func(tx *transaction) error {
			if tx.postgres {
				_, err := tx.ExecContext(ctx, `UPDATE failure_samples fs SET error_id = u.error_id
					FROM unnest(?::bigint[], ?::text[]) AS u(id, error_id) WHERE fs.id = u.id`, ids, errors)
				return err
			}
			for i, id := range ids {
				if _, err := tx.ExecContext(ctx, `UPDATE failure_samples SET error_id = ? WHERE id = ?`, errors[i], id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("store: write error ids: %w", err)
		}
	}
}

func (s *Store) unknownErrors(ctx context.Context) (ids []int64, errors []string, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT fs.id, fs.message, t.name FROM failure_samples fs JOIN tests t ON t.id = fs.test_id
		WHERE fs.error_id IS NULL LIMIT ?`, errorBatch)
	if err != nil {
		return nil, nil, fmt.Errorf("store: failures without an error id: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id            int64
			message, name string
		)
		if err := rows.Scan(&id, &message, &name); err != nil {
			return nil, nil, fmt.Errorf("store: scan failure without an error id: %w", err)
		}
		ids, errors = append(ids, id), append(errors, junit.ErrorID(message, name))
	}
	return ids, errors, rows.Err()
}

// ValidErrorID reports whether id has the form of an error ID.
func ValidErrorID(id string) bool {
	return len(id) == 16 && strings.Trim(id, "0123456789abcdef") == ""
}

// SharedError returns the problem with this ID, or ErrNotFound when no FLAKY
// or BROKEN test fails with it any more.
func (s *Store) SharedError(ctx context.Context, id string) (SharedError, error) {
	e := SharedError{ID: id}
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT fs.test_id), MAX(fs.created_at)`+errorTests+` AND fs.error_id = ?`, id).Scan(&e.Tests, &last); err != nil {
		return e, fmt.Errorf("store: error %s: %w", id, err)
	}
	if e.Tests == 0 || id == "" {
		return e, fmt.Errorf("%w: error %s", ErrNotFound, id)
	}
	e.LastSeen = time.UnixMilli(last.Int64).UTC()
	return e, s.describeError(ctx, &e, "", nil)
}
