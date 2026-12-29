package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// keepDays is how long the daily costs are kept. They are small, so there is
// no setting for it.
const keepDays = 366 * 24 * time.Hour

// Day is what flaky tests cost on one day (UTC).
type Day struct {
	// Date is the start of the day.
	Date time.Time
	CostSummary
	// FlakyTests is the number of FLAKY tests at the end of the day, or nil
	// if nobody counted them.
	FlakyTests *int
}

// Trend returns the days from since on that have data, oldest first. Empty
// names match everything.
func (s *Store) Trend(ctx context.Context, repo, suite string, since time.Time) ([]Day, error) {
	where, args := costFilter(repo, suite, since)
	rows, err := s.db.QueryContext(ctx, `SELECT d.day, SUM(d.builds), SUM(d.builds_broken), CAST(SUM(d.lost_ms) AS BIGINT),
			MAX(CASE WHEN d.lost_estimated THEN 1 ELSE 0 END), SUM(d.flaky_tests)`+where+` GROUP BY d.day ORDER BY d.day`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: trend: %w", err)
	}
	defer rows.Close()
	var out []Day
	for rows.Next() {
		var (
			d     Day
			at    int64
			flaky sql.NullInt64
		)
		if err := rows.Scan(&at, &d.Builds, &d.BuildsBroken, &d.LostMS, &d.LostEstimated, &flaky); err != nil {
			return nil, fmt.Errorf("store: scan day: %w", err)
		}
		d.Date = time.UnixMilli(at).UTC()
		if flaky.Valid {
			n := int(flaky.Int64)
			d.FlakyTests = &n
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Costs adds up the days from since on. Empty names match everything.
func (s *Store) Costs(ctx context.Context, repo, suite string, since time.Time) (CostSummary, error) {
	where, args := costFilter(repo, suite, since)
	var c CostSummary
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(d.builds), 0), COALESCE(SUM(d.builds_broken), 0),
			CAST(COALESCE(SUM(d.lost_ms), 0) AS BIGINT), COALESCE(MAX(CASE WHEN d.lost_estimated THEN 1 ELSE 0 END), 0)`+where, args...).
		Scan(&c.Builds, &c.BuildsBroken, &c.LostMS, &c.LostEstimated); err != nil {
		return c, fmt.Errorf("store: costs: %w", err)
	}
	return c, nil
}

func costFilter(repo, suite string, since time.Time) (string, []any) {
	from := ` FROM cost_days d JOIN repos re ON re.id = d.repo_id LEFT JOIN suites su ON su.id = d.suite_id WHERE d.day >= ?`
	args := []any{dayOf(since.UnixMilli())}
	if repo != "" {
		from += ` AND re.name = ?`
		args = append(args, repo)
	}
	if suite == "" {
		return from + ` AND d.suite_id = 0`, args
	}
	return from + ` AND su.name = ?`, append(args, suite)
}

// PruneCosts deletes the daily costs that are older than a year.
func (s *Store) PruneCosts(ctx context.Context, now time.Time) error {
	if _, err := s.exec(ctx, `DELETE FROM cost_days WHERE day < ?`, dayOf(now.Add(-keepDays).UnixMilli())); err != nil {
		return fmt.Errorf("store: prune costs: %w", err)
	}
	return nil
}

// TestDay counts the runs of one test on one day (UTC). A run with several
// variants counts once, with its worst result.
type TestDay struct {
	Date time.Time
	Runs int
	// Failed runs failed every attempt, and Retried ones passed in the end.
	Failed, Retried int
}

// TestDays returns the days from since on that a test ran, oldest first.
func (s *Store) TestDays(ctx context.Context, testID int64, since time.Time) ([]TestDay, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT day, COUNT(*), SUM(failed), SUM(CASE WHEN failed = 0 THEN retried ELSE 0 END)
		FROM (SELECT ru.started_at - ru.started_at % 86400000 AS day,
				MAX(CASE WHEN r.outcome = 'failed' THEN 1 ELSE 0 END) AS failed,
				MAX(CASE WHEN r.outcome = 'passed' AND r.failed_attempts > 0 THEN 1 ELSE 0 END) AS retried
			FROM results r JOIN runs ru ON ru.id = r.run_id
			WHERE r.test_id = ? AND r.outcome <> 'skipped' AND ru.started_at >= ?
			GROUP BY ru.id, ru.started_at) d
		GROUP BY day ORDER BY day`, testID, dayOf(since.UnixMilli()))
	if err != nil {
		return nil, fmt.Errorf("store: days of test %d: %w", testID, err)
	}
	defer rows.Close()
	var out []TestDay
	for rows.Next() {
		var (
			d  TestDay
			at int64
		)
		if err := rows.Scan(&at, &d.Runs, &d.Failed, &d.Retried); err != nil {
			return nil, fmt.Errorf("store: scan day of test: %w", err)
		}
		d.Date = time.UnixMilli(at).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}
