// Package store keeps run history and test status in SQLite. Ingest only
// appends runs and results; status is derived by Rescore.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite" // also registers the pure-Go "sqlite" driver
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

//go:embed migrations/*.sql
var migrations embed.FS

// samplesPerTest bounds failure_samples rows kept for each test.
const samplesPerTest = 5

// Store is a handle to one SQLite database. It is safe for concurrent use.
type Store struct {
	db *sql.DB
	// writer admits one write transaction at a time. SQLite has a single
	// writer anyway, but waiting here ends with the caller's context, while
	// SQLite gives up after busy_timeout however short the queue is.
	writer chan struct{}
}

// Open opens or creates the database at path and applies migrations.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	// A deferred transaction that reads before it writes gets SQLITE_BUSY
	// at once when another writer holds the lock, without waiting for
	// busy_timeout. Taking the write lock up front makes it wait.
	q.Add("_txlock", "immediate")
	db, err := sql.Open("sqlite", dbPath+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", dbPath, err)
	}
	s := &Store{db: db, writer: make(chan struct{}, 1)}
	if err := s.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// Migrate applies pending migrations in file-name order, each in its own
// transaction.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("store: list migrations: %w", err)
	}
	sort.Strings(names)
	for _, name := range names {
		version := strings.TrimSuffix(path.Base(name), ".sql")
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
			return fmt.Errorf("store: check migration %s: %w", version, err)
		}
		if n > 0 {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", version, err)
		}
		err = s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().UnixMilli())
			return err
		})
		if err != nil {
			return fmt.Errorf("store: apply migration %s: %w", version, err)
		}
	}
	return nil
}

// IsBusy reports whether err means another process kept the database locked.
func IsBusy(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code()&0xff == sqlite3.SQLITE_BUSY
}

func (s *Store) lockWriter(ctx context.Context) error {
	select {
	case s.writer <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) unlockWriter() { <-s.writer }

// exec runs one write statement outside a transaction.
func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := s.lockWriter(ctx); err != nil {
		return nil, err
	}
	defer s.unlockWriter()
	return s.db.ExecContext(ctx, query, args...)
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	if err := s.lockWriter(ctx); err != nil {
		return err
	}
	defer s.unlockWriter()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Run is the metadata of one upload.
type Run struct {
	Repo, Suite string
	SHA, Branch string
	PR          int
	CIRunID     string
	CIJob       string
	CIAttempt   int
	Variant     string
	StartedAt   time.Time
	CommitTime  time.Time
	Cancelled   bool
	// IdemKey makes ingest idempotent: a second upload with the same key
	// is ignored.
	IdemKey string
}

// IngestResult reports what Ingest stored.
type IngestResult struct {
	RunID         int64
	Duplicate     bool
	Total, Failed int
	InfraExcluded bool
}

// Ingest appends one run and its results in a single transaction.
func (s *Store) Ingest(ctx context.Context, run Run, results []junit.Result) (IngestResult, error) {
	if run.IdemKey == "" {
		return IngestResult{}, errors.New("store: ingest: empty idempotency key")
	}
	if run.Suite == "" {
		return IngestResult{}, errors.New("store: ingest: empty suite")
	}
	results = junit.Combine(results)
	var res IngestResult
	for _, r := range results {
		if r.Outcome == junit.Skipped {
			continue
		}
		res.Total++
		if r.Outcome == junit.Failed {
			res.Failed++
		}
	}
	res.InfraExcluded = score.InfraExcluded(res.Total, res.Failed)
	started := run.StartedAt.UnixMilli()
	now := time.Now().UnixMilli()

	err := s.tx(ctx, func(tx *sql.Tx) error {
		suiteID, err := ensureSuite(ctx, tx, run.Repo, run.Suite)
		if err != nil {
			return err
		}
		var commit any
		if !run.CommitTime.IsZero() {
			commit = run.CommitTime.UnixMilli()
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO runs
			(suite_id, sha, branch, pr, ci_run_id, ci_job, ci_attempt, variant, total, failed,
			 infra_excluded, cancelled, started_at, commit_time, created_at, idem_key)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (idem_key) DO NOTHING RETURNING id`,
			suiteID, run.SHA, run.Branch, run.PR, run.CIRunID, run.CIJob, run.CIAttempt, run.Variant,
			res.Total, res.Failed, res.InfraExcluded, run.Cancelled, started, commit, now, run.IdemKey,
		).Scan(&res.RunID)
		if errors.Is(err, sql.ErrNoRows) {
			res.Duplicate = true
			if err := tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE idem_key = ?`, run.IdemKey).Scan(&res.RunID); err != nil {
				return fmt.Errorf("find duplicate run: %w", err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("insert run: %w", err)
		}
		return insertResults(ctx, tx, suiteID, res.RunID, run, results)
	})
	if err != nil {
		return IngestResult{}, fmt.Errorf("store: ingest: %w", err)
	}
	return res, nil
}

func ensureSuite(ctx context.Context, tx *sql.Tx, repo, suite string) (int64, error) {
	repoID, err := ensureRepo(ctx, tx, repo)
	if err != nil {
		return 0, err
	}
	var suiteID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO suites (repo_id, name) VALUES (?, ?)
		ON CONFLICT (repo_id, name) DO UPDATE SET name = excluded.name RETURNING id`, repoID, suite).Scan(&suiteID)
	if err != nil {
		return 0, fmt.Errorf("upsert suite: %w", err)
	}
	return suiteID, nil
}

func insertResults(ctx context.Context, tx *sql.Tx, suiteID, runID int64, run Run, results []junit.Result) error {
	upsertTest, err := tx.PrepareContext(ctx, `INSERT INTO tests (suite_id, key_hash, key, classname, name, file, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (suite_id, key_hash) DO UPDATE SET
			last_seen = max(last_seen, excluded.last_seen),
			first_seen = min(first_seen, excluded.first_seen),
			file = CASE WHEN file = '' THEN excluded.file ELSE file END
		RETURNING id`)
	if err != nil {
		return fmt.Errorf("prepare test upsert: %w", err)
	}
	defer upsertTest.Close()
	insertResult, err := tx.PrepareContext(ctx, `INSERT INTO results
		(run_id, test_id, variant, outcome, attempts, failed_attempts, duration_ms, failure_fp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare result insert: %w", err)
	}
	defer insertResult.Close()
	insertSample, err := tx.PrepareContext(ctx, `INSERT INTO failure_samples (test_id, run_id, created_at, failure_fp, message)
		VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare sample insert: %w", err)
	}
	defer insertSample.Close()
	pruneSamples, err := tx.PrepareContext(ctx, `DELETE FROM failure_samples WHERE test_id = ? AND id NOT IN
		(SELECT id FROM failure_samples WHERE test_id = ? ORDER BY created_at DESC, id DESC LIMIT ?)`)
	if err != nil {
		return fmt.Errorf("prepare sample prune: %w", err)
	}
	defer pruneSamples.Close()

	started := run.StartedAt.UnixMilli()
	for _, r := range results {
		var testID int64
		hash := identity.Hash(r.Classname, r.Name, r.IdentityFile)
		if err := upsertTest.QueryRowContext(ctx, suiteID, hash, r.Key, r.Classname, r.Name, r.File, started, started).Scan(&testID); err != nil {
			return fmt.Errorf("upsert test %q: %w", r.Key, err)
		}
		variant := JoinVariant(run.Variant, r.Variant)
		if _, err := insertResult.ExecContext(ctx, runID, testID, variant, string(r.Outcome),
			r.Attempts, r.FailedAttempts, r.DurationMS, r.FailureFP); err != nil {
			return fmt.Errorf("insert result %q: %w", r.Key, err)
		}
		if r.FailedAttempts > 0 && r.Message != "" {
			if _, err := insertSample.ExecContext(ctx, testID, runID, started, r.FailureFP, r.Message); err != nil {
				return fmt.Errorf("insert failure sample: %w", err)
			}
			if _, err := pruneSamples.ExecContext(ctx, testID, testID, samplesPerTest); err != nil {
				return fmt.Errorf("prune failure samples: %w", err)
			}
		}
	}
	return nil
}

// JoinVariant combines a run-level variant (an OS from a CI matrix) with a
// report-level one (a Playwright project).
func JoinVariant(run, result string) string {
	switch {
	case run == "":
		return result
	case result == "":
		return run
	}
	return run + "/" + result
}

// Retain deletes results and runs that started before cutoff, batch rows at
// a time so the writer lock is held briefly. Status, quarantine and audit
// rows are kept. It returns the number of results deleted.
func (s *Store) Retain(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = 10_000
	}
	c := cutoff.UnixMilli()
	var total int64
	for {
		res, err := s.exec(ctx, `DELETE FROM results WHERE rowid IN (
			SELECT r.rowid FROM results r JOIN runs ru ON ru.id = r.run_id
			WHERE ru.started_at < ? LIMIT ?)`, c, batch)
		if err != nil {
			return total, fmt.Errorf("store: retain results: %w", err)
		}
		n, _ := res.RowsAffected()
		total += n
		if n == 0 {
			break
		}
	}
	for {
		res, err := s.exec(ctx, `DELETE FROM runs WHERE id IN (
			SELECT id FROM runs WHERE started_at < ? LIMIT ?)`, c, batch)
		if err != nil {
			return total, fmt.Errorf("store: retain runs: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			break
		}
	}
	return total, nil
}

// Protected decides whether a run counts as a protected-branch run.
type Protected func(branch string, pr int) bool

// ProtectedBranches returns a Protected that matches non-PR runs whose
// branch matches one of the path.Match patterns (for example "release/*").
func ProtectedBranches(patterns []string) Protected {
	return func(branch string, pr int) bool {
		if pr != 0 {
			return false
		}
		for _, p := range patterns {
			if ok, _ := path.Match(p, branch); ok {
				return true
			}
		}
		return false
	}
}

type statusKey struct {
	testID  int64
	variant string
}

// Rescore re-evaluates every test and variant with results in the window
// or a stored status, and writes test_status. It streams results grouped by
// test so memory does not grow with history. It returns the number of
// statuses written.
func (s *Store) Rescore(ctx context.Context, now time.Time, cfg score.Config, protected Protected) (int, error) {
	return s.rescore(ctx, now, cfg, protected, nil)
}

// maxRescoreRuns bounds the run ids bound into one query.
const maxRescoreRuns = 500

// RescoreRuns re-evaluates only the tests that have results in the given
// runs. It is what keeps status fresh between full rescores.
func (s *Store) RescoreRuns(ctx context.Context, runIDs []int64, now time.Time, cfg score.Config, protected Protected) (int, error) {
	total := 0
	for len(runIDs) > 0 {
		batch := runIDs[:min(len(runIDs), maxRescoreRuns)]
		runIDs = runIDs[len(batch):]
		n, err := s.rescore(ctx, now, cfg, protected, batch)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func (s *Store) rescore(ctx context.Context, now time.Time, cfg score.Config, protected Protected, runIDs []int64) (int, error) {
	// subset limits the tests to those with results in runIDs; nil means all.
	subset, subArgs := "", []any(nil)
	if runIDs != nil {
		if len(runIDs) == 0 {
			return 0, nil
		}
		subset = ` AND r.test_id IN (SELECT test_id FROM results WHERE run_id IN (?` + strings.Repeat(", ?", len(runIDs)-1) + `))`
		for _, id := range runIDs {
			subArgs = append(subArgs, id)
		}
	}
	prev, err := s.loadStatuses(ctx, strings.ReplaceAll(subset, "r.test_id", "test_id"), subArgs)
	if err != nil {
		return 0, err
	}
	args := append([]any{now.Add(-cfg.Window).UnixMilli(), now.UnixMilli()}, subArgs...)
	rows, err := s.db.QueryContext(ctx, `SELECT r.test_id, r.variant, ru.id, ru.sha, ru.branch, ru.pr,
			ru.started_at, ru.commit_time, r.attempts, r.failed_attempts, ru.infra_excluded, ru.cancelled
		FROM runs ru JOIN results r ON r.run_id = ru.id
		WHERE ru.started_at >= ? AND ru.started_at <= ?`+subset+`
		ORDER BY r.test_id, r.variant`, args...)
	if err != nil {
		return 0, fmt.Errorf("store: rescore query: %w", err)
	}
	defer rows.Close()

	next := map[statusKey]score.Status{}
	var (
		cur  statusKey
		obs  []score.Observation
		have bool
	)
	flush := func() {
		if !have {
			return
		}
		var p *score.Status
		if st, ok := prev[cur]; ok {
			p = &st
		}
		next[cur] = score.Evaluate(obs, p, now, cfg)
		obs = obs[:0]
	}
	for rows.Next() {
		var (
			k                        statusKey
			runID, started           int64
			sha, branch              string
			pr, attempts, failed     int
			commit                   sql.NullInt64
			infraExcluded, cancelled bool
		)
		if err := rows.Scan(&k.testID, &k.variant, &runID, &sha, &branch, &pr, &started, &commit,
			&attempts, &failed, &infraExcluded, &cancelled); err != nil {
			return 0, fmt.Errorf("store: rescore scan: %w", err)
		}
		if !have || k != cur {
			flush()
			cur, have = k, true
		}
		o := score.Observation{
			RunID:          strconv.FormatInt(runID, 10),
			SHA:            sha,
			Branch:         branch,
			Protected:      protected(branch, pr),
			Time:           time.UnixMilli(started).UTC(),
			Attempts:       attempts,
			FailedAttempts: failed,
			InfraExcluded:  infraExcluded,
			Cancelled:      cancelled,
		}
		if commit.Valid {
			o.CommitTime = time.UnixMilli(commit.Int64).UTC()
		}
		obs = append(obs, o)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: rescore rows: %w", err)
	}
	flush()
	for k, p := range prev {
		if _, ok := next[k]; !ok {
			next[k] = score.Evaluate(nil, &p, now, cfg)
		}
	}
	if err := s.writeStatuses(ctx, next, now); err != nil {
		return 0, err
	}
	return len(next), nil
}

func (s *Store) loadStatuses(ctx context.Context, where string, args []any) (map[statusKey]score.Status, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT test_id, variant, state, since FROM test_status WHERE 1 = 1`+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: load statuses: %w", err)
	}
	defer rows.Close()
	out := map[statusKey]score.Status{}
	for rows.Next() {
		var (
			k     statusKey
			state string
			since int64
		)
		if err := rows.Scan(&k.testID, &k.variant, &state, &since); err != nil {
			return nil, fmt.Errorf("store: scan status: %w", err)
		}
		out[k] = score.Status{State: score.State(state), Since: time.UnixMilli(since).UTC()}
	}
	return out, rows.Err()
}

// statusBatch bounds one write transaction, so uploads get their turn during
// a large rescore.
const statusBatch = 5000

func (s *Store) writeStatuses(ctx context.Context, next map[statusKey]score.Status, now time.Time) error {
	for keys := range slices.Chunk(slices.Collect(maps.Keys(next)), statusBatch) {
		if err := s.writeStatusBatch(ctx, keys, next, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) writeStatusBatch(ctx context.Context, keys []statusKey, next map[statusKey]score.Status, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO test_status
			(test_id, variant, state, score, rank, runs, red_runs, commits, mixed_commits, flips, last_evidence, since, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (test_id, variant) DO UPDATE SET
				state = excluded.state, score = excluded.score, rank = excluded.rank, runs = excluded.runs,
				red_runs = excluded.red_runs, commits = excluded.commits, mixed_commits = excluded.mixed_commits,
				flips = excluded.flips, last_evidence = excluded.last_evidence, since = excluded.since,
				updated_at = excluded.updated_at`)
		if err != nil {
			return fmt.Errorf("store: prepare status upsert: %w", err)
		}
		defer stmt.Close()
		for _, k := range keys {
			st := next[k]
			var last any
			if !st.LastEvidence.IsZero() {
				last = st.LastEvidence.UnixMilli()
			}
			if _, err := stmt.ExecContext(ctx, k.testID, k.variant, string(st.State), st.Score, st.Rank, st.Runs,
				st.RedRuns, st.Commits, st.MixedCommits, st.Flips, last, st.Since.UnixMilli(), now.UnixMilli()); err != nil {
				return fmt.Errorf("store: write status: %w", err)
			}
		}
		return nil
	})
}

// TestStatus is a stored status joined with the test's identity.
type TestStatus struct {
	TestID      int64  `json:"test_id"`
	Repo        string `json:"repo,omitempty"`
	Suite       string `json:"suite"`
	Key         string `json:"key"`
	Classname   string `json:"classname"`
	Name        string `json:"name"`
	File        string `json:"file,omitempty"`
	Variant     string `json:"variant,omitempty"`
	LastFailure string `json:"last_failure,omitempty"`
	score.Status
}

// Filter selects statuses. Empty fields match everything.
type Filter struct {
	Repo   string
	Suite  string
	TestID int64
	States []score.State
	Limit  int
}

// Statuses lists stored statuses, highest rank first.
func (s *Store) Statuses(ctx context.Context, f Filter) ([]TestStatus, error) {
	query := `SELECT t.id, re.name, su.name, t.key, t.classname, t.name, t.file, ts.variant, ts.state, ts.score, ts.rank,
			ts.runs, ts.red_runs, ts.commits, ts.mixed_commits, ts.flips, ts.last_evidence, ts.since,
			COALESCE((SELECT fs.message FROM failure_samples fs WHERE fs.test_id = t.id
				ORDER BY fs.created_at DESC, fs.id DESC LIMIT 1), '')
		FROM test_status ts
		JOIN tests t ON t.id = ts.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id
		WHERE 1 = 1`
	var args []any
	if f.Repo != "" {
		query += ` AND re.name = ?`
		args = append(args, f.Repo)
	}
	if f.Suite != "" {
		query += ` AND su.name = ?`
		args = append(args, f.Suite)
	}
	if f.TestID != 0 {
		query += ` AND t.id = ?`
		args = append(args, f.TestID)
	}
	if len(f.States) > 0 {
		query += ` AND ts.state IN (?` + strings.Repeat(", ?", len(f.States)-1) + `)`
		for _, st := range f.States {
			args = append(args, string(st))
		}
	}
	query += ` ORDER BY ts.rank DESC, ts.score DESC, su.name, t.key, ts.variant`
	if f.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query statuses: %w", err)
	}
	defer rows.Close()
	var out []TestStatus
	for rows.Next() {
		var (
			ts    TestStatus
			state string
			last  sql.NullInt64
			since int64
		)
		if err := rows.Scan(&ts.TestID, &ts.Repo, &ts.Suite, &ts.Key, &ts.Classname, &ts.Name, &ts.File, &ts.Variant, &state,
			&ts.Status.Score, &ts.Rank, &ts.Runs, &ts.RedRuns, &ts.Commits, &ts.MixedCommits, &ts.Flips,
			&last, &since, &ts.LastFailure); err != nil {
			return nil, fmt.Errorf("store: scan status: %w", err)
		}
		ts.State = score.State(state)
		ts.Since = time.UnixMilli(since).UTC()
		if last.Valid {
			ts.LastEvidence = time.UnixMilli(last.Int64).UTC()
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}
