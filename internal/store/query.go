package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// RunInfo is the stored metadata of one run.
type RunInfo struct {
	ID            int64     `json:"id"`
	Repo          string    `json:"repo,omitempty"`
	Suite         string    `json:"suite"`
	SHA           string    `json:"sha,omitempty"`
	Branch        string    `json:"branch,omitempty"`
	PR            int       `json:"pr,omitempty"`
	CIRunID       string    `json:"ci_run_id,omitempty"`
	CIJob         string    `json:"ci_job,omitempty"`
	CIAttempt     int       `json:"ci_attempt,omitempty"`
	Variant       string    `json:"variant,omitempty"`
	Total         int       `json:"total"`
	Failed        int       `json:"failed"`
	InfraExcluded bool      `json:"infra_excluded,omitempty"`
	Cancelled     bool      `json:"cancelled,omitempty"`
	StartedAt     time.Time `json:"started_at"`
	CommitTime    time.Time `json:"commit_time,omitzero"`
}

const runColumns = `ru.id, re.name, su.name, ru.sha, ru.branch, ru.pr, ru.ci_run_id, ru.ci_job, ru.ci_attempt,
	ru.variant, ru.total, ru.failed, ru.infra_excluded, ru.cancelled, ru.started_at, ru.commit_time`

const runJoins = ` FROM runs ru JOIN suites su ON su.id = ru.suite_id JOIN repos re ON re.id = su.repo_id`

type scanner interface{ Scan(dest ...any) error }

func scanRun(sc scanner) (RunInfo, error) {
	var (
		r       RunInfo
		started int64
		commit  sql.NullInt64
	)
	err := sc.Scan(&r.ID, &r.Repo, &r.Suite, &r.SHA, &r.Branch, &r.PR, &r.CIRunID, &r.CIJob, &r.CIAttempt,
		&r.Variant, &r.Total, &r.Failed, &r.InfraExcluded, &r.Cancelled, &started, &commit)
	r.StartedAt = time.UnixMilli(started).UTC()
	r.CommitTime = optTime(commit)
	return r, err
}

// RunFilter selects runs, newest first.
type RunFilter struct {
	Repo, Suite string
	Branch      string
	PR          int
	// NoPR leaves out pull requests. A fork can open one from a branch of any
	// name, also main.
	NoPR bool
	// SHA is a commit or the start of one. See ValidSHAPrefix.
	SHA   string
	Limit int
}

var shaPrefix = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// ValidSHAPrefix reports whether s can be the start of a commit ID and is long
// enough to mean one commit.
func ValidSHAPrefix(s string) bool { return shaPrefix.MatchString(s) }

// CIRun is an upload seen from the CI.
type CIRun struct {
	RunID   string `json:"run_id"`
	Attempt int    `json:"attempt,omitempty"`
	Job     string `json:"job,omitempty"`
}

// CIRuns lists what the CI runs of a repository have uploaded.
func (s *Store) CIRuns(ctx context.Context, repo string) ([]CIRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ru.ci_run_id, ru.ci_attempt, ru.ci_job`+runJoins+`
		WHERE re.name = ? AND ru.ci_run_id <> '' ORDER BY 1, 2, 3`, repo)
	if err != nil {
		return nil, fmt.Errorf("store: list CI runs: %w", err)
	}
	defer rows.Close()
	out := []CIRun{}
	for rows.Next() {
		var r CIRun
		if err := rows.Scan(&r.RunID, &r.Attempt, &r.Job); err != nil {
			return nil, fmt.Errorf("store: scan CI run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Runs lists recent runs.
func (s *Store) Runs(ctx context.Context, f RunFilter) ([]RunInfo, error) {
	query := `SELECT ` + runColumns + runJoins + ` WHERE 1 = 1`
	var args []any
	if f.Repo != "" {
		query += ` AND re.name = ?`
		args = append(args, f.Repo)
	}
	if f.Suite != "" {
		query += ` AND su.name = ?`
		args = append(args, f.Suite)
	}
	if f.Branch != "" {
		query += ` AND ru.branch = ?`
		args = append(args, f.Branch)
	}
	if f.PR != 0 {
		query += ` AND ru.pr = ?`
		args = append(args, f.PR)
	}
	if f.NoPR {
		query += ` AND ru.pr = 0`
	}
	if f.SHA != "" {
		if !ValidSHAPrefix(f.SHA) {
			return nil, fmt.Errorf("store: %q is not a commit", f.SHA)
		}
		query += ` AND LOWER(ru.sha) LIKE ?`
		args = append(args, strings.ToLower(f.SHA)+"%")
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	query += ` ORDER BY ru.started_at DESC, ru.id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer rows.Close()
	var out []RunInfo
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunTest is one test of a run that failed at least one attempt.
type RunTest struct {
	TestID         int64       `json:"test_id"`
	Key            string      `json:"key"`
	File           string      `json:"file,omitempty"`
	Owner          string      `json:"owner,omitempty"`
	Variant        string      `json:"variant,omitempty"`
	Outcome        string      `json:"outcome"`
	Attempts       int         `json:"attempts"`
	FailedAttempts int         `json:"failed_attempts"`
	State          score.State `json:"state,omitempty"`
	Quarantined    string      `json:"quarantined,omitempty"`
	// BrokenAnywhere is set when the test is BROKEN in any variant, which
	// stops quarantine from muting it, as in QuarantineEntry.Muted.
	BrokenAnywhere bool `json:"broken_anywhere,omitempty"`
	// Known is set when the test had already failed with this error for no
	// reason in the code.
	Known   bool   `json:"known_failure,omitempty"`
	Message string `json:"message,omitempty"`
	// Explained is set when it is known by now that the error is flaky, also
	// if only this run or a later one showed it. That somebody accepted the
	// error with quarantine does not count.
	Explained bool `json:"-"`
	// BrokenBefore is set when the test was BROKEN before the code of this
	// run, maybe with another error. See SeenOnProtected.
	BrokenBefore bool `json:"-"`

	fp string
}

// Muted reports whether this failure is covered by quarantine.
func (t RunTest) Muted() bool {
	return t.Quarantined != "" && !t.BrokenAnywhere && !t.NewError()
}

// NewError reports whether quarantine does not cover this failure because the
// test never failed like this before.
func (t RunTest) NewError() bool { return t.Quarantined == ModeMuteKnown && !t.Known }

// RunSummary is a run with every test that failed an attempt in it.
type RunSummary struct {
	Run   RunInfo   `json:"run"`
	Tests []RunTest `json:"tests"`
	// Pending is set by the server while the run waits to be scored, so
	// states may not include it yet.
	Pending bool `json:"pending,omitempty"`
}

// summaryMessages is how many tests of a summary carry their failure
// message. A run that broke every test would otherwise make a response of
// hundreds of megabytes.
const summaryMessages = 500

// RunSummary returns one run and its failing or retried tests, failures
// first.
func (s *Store) RunSummary(ctx context.Context, runID int64, now time.Time) (RunSummary, error) {
	var sum RunSummary
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+runJoins+` WHERE ru.id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return sum, fmt.Errorf("%w: run %d", ErrNotFound, runID)
	}
	if err != nil {
		return sum, fmt.Errorf("store: run %d: %w", runID, err)
	}
	sum.Run = r
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.key, t.file, `+ownerSQL+`, r.variant, r.outcome, r.attempts, r.failed_attempts,
			COALESCE(ts.state, ''),
			COALESCE(q.mode, ''),
			`+brokenSQL+`,
			r.failure_fp, ru.created_at, COALESCE(f.cause, ''),
			CASE WHEN ROW_NUMBER() OVER (ORDER BY CASE r.outcome WHEN 'failed' THEN 0 ELSE 1 END, t.key, r.variant) <= ?
				THEN COALESCE((SELECT fs.message FROM failure_samples fs WHERE fs.test_id = t.id AND fs.run_id = r.run_id
					ORDER BY fs.id DESC LIMIT 1), '') ELSE '' END
		FROM results r
		JOIN runs ru ON ru.id = r.run_id
		JOIN tests t ON t.id = r.test_id
		LEFT JOIN failures f ON f.run_id = r.run_id AND f.test_id = r.test_id AND f.variant = r.variant
		LEFT JOIN test_status ts ON ts.test_id = r.test_id AND ts.variant = r.variant`+activeJoin+`
		WHERE r.run_id = ? AND r.failed_attempts > 0
		ORDER BY CASE r.outcome WHEN 'failed' THEN 0 ELSE 1 END, t.key, r.variant`, summaryMessages, now.UnixMilli(), runID)
	if err != nil {
		return sum, fmt.Errorf("store: run %d tests: %w", runID, err)
	}
	defer rows.Close()
	var (
		ids     []int64
		created int64
	)
	for rows.Next() {
		var (
			t            RunTest
			state, cause string
		)
		if err := rows.Scan(&t.TestID, &t.Key, &t.File, &t.Owner, &t.Variant, &t.Outcome, &t.Attempts, &t.FailedAttempts,
			&state, &t.Quarantined, &t.BrokenAnywhere, &t.fp, &created, &cause, &t.Message); err != nil {
			return sum, fmt.Errorf("store: scan run test: %w", err)
		}
		t.State, t.BrokenBefore = score.State(state), cause == causeBroken
		sum.Tests = append(sum.Tests, t)
		ids = append(ids, t.TestID)
	}
	if err := rows.Err(); err != nil {
		return sum, fmt.Errorf("store: run %d tests: %w", runID, err)
	}
	known, err := s.knownErrors(ctx, ids)
	if err != nil {
		return sum, err
	}
	for i := range sum.Tests {
		// As of the upload, so that the verdict agrees with the build even if
		// this run, or a later one, made the error known.
		sum.Tests[i].Known = known.covers(ids[i], sum.Tests[i].fp, time.UnixMilli(created))
		sum.Tests[i].Explained = known.proven(ids[i], sum.Tests[i].fp)
	}
	return sum, nil
}

// SeenOnProtected returns, for the tests of a run that were BROKEN before it,
// whether a protected branch had the same error by then. The result has the
// order of sum.Tests.
func (s *Store) SeenOnProtected(ctx context.Context, sum RunSummary, protected Protected) ([]bool, error) {
	var ids []int64
	for _, t := range sum.Tests {
		if t.BrokenBefore {
			ids = append(ids, t.TestID)
		}
	}
	seen := map[statusKey]map[string]bool{}
	for batch := range slices.Chunk(ids, maxRunIDs) {
		if err := s.addProtectedErrors(ctx, seen, batch, sum.Run, protected); err != nil {
			return nil, err
		}
	}
	out := make([]bool, len(sum.Tests))
	for i, t := range sum.Tests {
		errors := seen[statusKey{t.TestID, t.Variant}]
		out[i] = t.BrokenBefore && !slices.ContainsFunc(eachError(t.fp), func(fp string) bool { return !errors[fp] })
	}
	return out, nil
}

// eachError is junit.Fingerprints with "" for a failure without a message.
func eachError(fp string) []string {
	if fp == "" {
		return []string{""}
	}
	return junit.Fingerprints(fp)
}

func (s *Store) addProtectedErrors(ctx context.Context, out map[statusKey]map[string]bool, tests []int64, run RunInfo, protected Protected) error {
	in, args := anyOf(s.db.postgres, tests)
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT f.test_id, f.variant, f.failure_fp, ru.branch
		FROM failures f JOIN runs ru ON ru.id = f.run_id
		WHERE f.test_id `+in+` AND f.red AND ru.pr = 0 AND ru.sha <> ? AND ru.started_at < ?`, append(args, run.SHA, run.StartedAt.UnixMilli())...)
	if err != nil {
		return fmt.Errorf("store: errors on protected branches: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k          statusKey
			fp, branch string
		)
		if err := rows.Scan(&k.testID, &k.variant, &fp, &branch); err != nil {
			return fmt.Errorf("store: scan error on a protected branch: %w", err)
		}
		if !protected(branch, 0) {
			continue
		}
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		for _, fp := range eachError(fp) {
			out[k][fp] = true
		}
	}
	return rows.Err()
}

// HistoryEntry is one result of a test.
type HistoryEntry struct {
	RunID          int64     `json:"run_id"`
	SHA            string    `json:"sha,omitempty"`
	Branch         string    `json:"branch,omitempty"`
	PR             int       `json:"pr,omitempty"`
	Variant        string    `json:"variant,omitempty"`
	Outcome        string    `json:"outcome"`
	Attempts       int       `json:"attempts"`
	FailedAttempts int       `json:"failed_attempts"`
	DurationMS     int64     `json:"duration_ms"`
	StartedAt      time.Time `json:"started_at"`
}

// FailureSample is a stored, redacted failure message.
type FailureSample struct {
	RunID     int64     `json:"run_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Known is set for an error the test is known for.
	Known bool `json:"known_failure,omitempty"`
	// Explained is as in RunTest.
	Explained bool   `json:"-"`
	Message   string `json:"message"`
	// ErrorID names the SharedError, if other tests fail with it, and
	// OtherTests is how many do.
	ErrorID    string `json:"error_id,omitempty"`
	OtherTests int    `json:"other_tests_with_error,omitempty"`
}

// TestDetail is one test with its statuses, recent results, failure
// samples and quarantine entry.
type TestDetail struct {
	ID         int64            `json:"id"`
	Repo       string           `json:"repo,omitempty"`
	Suite      string           `json:"suite"`
	Key        string           `json:"key"`
	Classname  string           `json:"classname"`
	Name       string           `json:"name"`
	File       string           `json:"file,omitempty"`
	Owner      string           `json:"owner,omitempty"`
	FirstSeen  time.Time        `json:"first_seen"`
	LastSeen   time.Time        `json:"last_seen"`
	Statuses   []TestStatus     `json:"statuses"`
	History    []HistoryEntry   `json:"history"`
	Samples    []FailureSample  `json:"samples"`
	Quarantine *QuarantineEntry `json:"quarantine,omitempty"`
	// Runners are the test runners of the newest run in History that is known
	// to have any. It has several when one upload had their reports together.
	Runners []string `json:"runners,omitempty"`
}

// Test returns the detail of one test with up to limit recent results.
func (s *Store) Test(ctx context.Context, testID int64, limit int, now time.Time) (TestDetail, error) {
	var (
		d           TestDetail
		first, last int64
	)
	err := s.db.QueryRowContext(ctx, `SELECT t.id, re.name, su.name, t.key, t.classname, t.name, t.file, `+ownerSQL+`, t.first_seen, t.last_seen
		FROM tests t JOIN suites su ON su.id = t.suite_id JOIN repos re ON re.id = su.repo_id`+activeJoin+` WHERE t.id = ?`, now.UnixMilli(), testID).
		Scan(&d.ID, &d.Repo, &d.Suite, &d.Key, &d.Classname, &d.Name, &d.File, &d.Owner, &first, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("%w: test %d", ErrNotFound, testID)
	}
	if err != nil {
		return d, fmt.Errorf("store: test %d: %w", testID, err)
	}
	d.FirstSeen, d.LastSeen = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()

	if d.Statuses, err = s.Statuses(ctx, Filter{TestID: testID}, now); err != nil {
		return d, err
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ru.id, ru.sha, ru.branch, ru.pr, r.variant, r.outcome, r.attempts,
			r.failed_attempts, r.duration_ms, ru.started_at, ru.runner
		FROM results r JOIN runs ru ON ru.id = r.run_id
		WHERE r.test_id = ? ORDER BY ru.started_at DESC, ru.id DESC LIMIT ?`, testID, limit)
	if err != nil {
		return d, fmt.Errorf("store: test history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			h       HistoryEntry
			started int64
			runner  string
		)
		if err := rows.Scan(&h.RunID, &h.SHA, &h.Branch, &h.PR, &h.Variant, &h.Outcome, &h.Attempts,
			&h.FailedAttempts, &h.DurationMS, &started, &runner); err != nil {
			return d, fmt.Errorf("store: scan history: %w", err)
		}
		h.StartedAt = time.UnixMilli(started).UTC()
		if h.StartedAt.After(d.LastSeen) {
			d.LastSeen = h.StartedAt
		}
		d.History = append(d.History, h)
		if len(d.Runners) == 0 && runner != "" {
			d.Runners = strings.Split(runner, ",")
		}
	}
	if err := rows.Err(); err != nil {
		return d, err
	}

	known, err := s.knownErrors(ctx, []int64{testID})
	if err != nil {
		return d, err
	}
	srows, err := s.db.QueryContext(ctx, `SELECT COALESCE(run_id, 0), created_at, failure_fp, COALESCE(error_id, ''), message FROM failure_samples
		WHERE test_id = ? ORDER BY created_at DESC, id DESC`, testID)
	if err != nil {
		return d, fmt.Errorf("store: failure samples: %w", err)
	}
	defer srows.Close()
	for srows.Next() {
		var (
			fs      FailureSample
			created int64
			fp      string
		)
		if err := srows.Scan(&fs.RunID, &created, &fp, &fs.ErrorID, &fs.Message); err != nil {
			return d, fmt.Errorf("store: scan sample: %w", err)
		}
		fs.Known = known.covers(testID, fp, time.Now().Add(time.Second))
		fs.Explained = known.proven(testID, fp)
		fs.CreatedAt = time.UnixMilli(created).UTC()
		d.Samples = append(d.Samples, fs)
	}
	if err := srows.Err(); err != nil {
		return d, err
	}
	srows.Close()
	errorIDs := make([]string, len(d.Samples))
	for i, fs := range d.Samples {
		errorIDs[i] = fs.ErrorID
	}
	shared, err := s.otherTests(ctx, testID, errorIDs)
	if err != nil {
		return d, err
	}
	for i, fs := range d.Samples {
		if d.Samples[i].OtherTests = shared[fs.ErrorID]; d.Samples[i].OtherTests == 0 {
			d.Samples[i].ErrorID = ""
		}
	}

	q, err := s.QuarantineList(ctx, QuarantineFilter{TestID: testID}, now)
	if err != nil {
		return d, err
	}
	if len(q) > 0 {
		d.Quarantine = &q[0]
	}
	return d, nil
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
