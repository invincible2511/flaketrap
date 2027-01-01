// Package store keeps run history and test status in SQLite or PostgreSQL.
// Ingest only appends runs and results; status is derived by Rescore.
package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

//go:embed migrations/*.sql migrations/postgres/*.sql
var migrations embed.FS

// samplesPerTest bounds failure_samples rows kept for each test.
const samplesPerTest = 5

// Store is a handle to one database. It is safe for concurrent use.
type Store struct {
	db *database
	// writer admits one write transaction at a time. SQLite has a single
	// writer anyway, but waiting here ends with the caller's context, while
	// SQLite gives up after busy_timeout however short the queue is.
	writer chan struct{}
	locks  [lockCount]chan struct{} // SQLite only
	// conn is the connection that holds the lock of WithLock; writes use it.
	conn *sql.Conn

	wrote    chan struct{} // tells tidyLog about a write; SQLite only
	stopTidy context.CancelFunc
	tidied   chan struct{} // closed when tidyLog has ended
}

// Open opens the database and applies migrations. db is the path of a
// SQLite file, which is created if needed, or the URL of a PostgreSQL
// database.
func Open(ctx context.Context, db string) (*Store, error) {
	var (
		conn *sql.DB
		err  error
	)
	switch {
	case misspelled(db):
		err = errors.New("write a PostgreSQL connection as a URL, postgres://user:password@host/database")
	case IsPostgres(db):
		conn, err = openPostgres(db)
	default:
		conn, err = openSQLite(db)
	}
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", Redact(db), err)
	}
	s := &Store{db: &database{DB: conn, postgres: IsPostgres(db)}, writer: make(chan struct{}, 1)}
	for i := range s.locks {
		s.locks[i] = make(chan struct{}, 1)
	}
	if err := s.Migrate(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	if !s.db.postgres {
		var ctx context.Context
		ctx, s.stopTidy = context.WithCancel(context.Background())
		s.wrote = make(chan struct{}, 1)
		s.tidied = make(chan struct{})
		go func() {
			defer close(s.tidied)
			s.tidyLog(ctx)
		}()
	}
	return s, nil
}

// Close releases the database.
func (s *Store) Close() error {
	if s.stopTidy != nil {
		s.stopTidy()
		<-s.tidied
	}
	return s.db.Close()
}

// Migrate applies pending migrations in file-name order.
func (s *Store) Migrate(ctx context.Context) error {
	if s.db.postgres {
		// One transaction for all, behind a lock, so that servers starting
		// together do not run the same migration twice.
		return s.tx(ctx, func(tx *transaction) error {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?)`, migrateLock); err != nil {
				return fmt.Errorf("store: lock for migrations: %w", err)
			}
			if err := checkPostgres(ctx, tx); err != nil {
				return fmt.Errorf("store: %w", err)
			}
			return migrate(ctx, tx, "migrations/postgres/*.sql", func(fn func(*transaction) error) error { return fn(tx) })
		})
	}
	return migrate(ctx, s.db, "migrations/*.sql", func(fn func(*transaction) error) error { return s.tx(ctx, fn) })
}

// migrateLock is the PostgreSQL advisory lock held while migrating. The
// number only has to differ from what other programs in the database use.
const migrateLock = 0x666c616b65 << 8

// migrate applies the files matching glob that db has not seen, each in a
// transaction that inTx provides.
func migrate(ctx context.Context, db queryer, glob string, inTx func(func(*transaction) error) error) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	names, err := fs.Glob(migrations, glob)
	if err != nil {
		return fmt.Errorf("store: list migrations: %w", err)
	}
	sort.Strings(names)
	for _, name := range names {
		version := strings.TrimSuffix(path.Base(name), ".sql")
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
			return fmt.Errorf("store: check migration %s: %w", version, err)
		}
		if n > 0 {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", version, err)
		}
		err = inTx(func(tx *transaction) error {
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

// lockWriter waits for this process's turn to write to SQLite. PostgreSQL
// has many writers, so there is nothing to wait for.
func (s *Store) lockWriter(ctx context.Context) error {
	if s.db.postgres {
		return nil
	}
	select {
	case s.writer <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) unlockWriter() {
	if s.db.postgres {
		return
	}
	<-s.writer
	select {
	case s.wrote <- struct{}{}:
	default: // tidyLog has not looked yet, or does not run
	}
}

// exec runs one write statement outside a transaction.
func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := s.lockWriter(ctx); err != nil {
		return nil, err
	}
	defer s.unlockWriter()
	if s.conn != nil {
		query, args = adapt(s.db.postgres, query, args)
		return s.conn.ExecContext(ctx, query, args...)
	}
	return s.db.ExecContext(ctx, query, args...)
}

// txAttempts bounds how often a transaction that PostgreSQL ended because of
// another one is run again.
const txAttempts = 3

// tx runs fn in a transaction. fn may run more than once, so it must not
// keep results of an earlier attempt.
func (s *Store) tx(ctx context.Context, fn func(*transaction) error) error {
	if err := s.lockWriter(ctx); err != nil {
		return err
	}
	defer s.unlockWriter()
	for attempt := 1; ; attempt++ {
		err := s.tryTx(ctx, fn)
		if err == nil || attempt == txAttempts || !retryable(err) {
			return err
		}
	}
}

func (s *Store) tryTx(ctx context.Context, fn func(*transaction) error) error {
	begin := s.db.BeginTx
	if s.conn != nil {
		begin = s.conn.BeginTx
	}
	tx, err := begin(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(&transaction{Tx: tx, postgres: s.db.postgres}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Run is the metadata of one upload.
type Run struct {
	Repo, Suite string
	SHA, Branch string
	// Tree is the git tree of SHA, if known.
	Tree       string
	PR         int
	CIRunID    string
	CIJob      string
	CIAttempt  int
	Variant    string
	StartedAt  time.Time
	CommitTime time.Time
	Cancelled  bool
	// Duration is how long the tests took with all reruns, or 0 if nobody
	// measured it.
	Duration time.Duration
	// Owners says who owns a test, by key. "" removes the owner, and a test
	// that is left out keeps the one it had.
	Owners map[string]string
	// IdemKey makes ingest idempotent: a second upload with the same key
	// is ignored.
	IdemKey string
}

// maxOwner bounds the owners of one test, which are shown in tables. The rest
// becomes "...".
const maxOwner = 200

// owner returns the owner of the test with key as text for the database, or
// nil if the run does not know it.
func (r Run) owner(key string) *string {
	o, ok := r.Owners[key]
	if !ok {
		return nil
	}
	var b strings.Builder
	for _, w := range strings.FieldsFunc(strings.ToValidUTF8(o, ""), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		if b.Len()+1+len(w) > maxOwner {
			b.WriteString(" ...")
			break
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
	}
	o = strings.TrimSpace(b.String())
	return &o
}

// ownerSQL selects the owner of test t. One that a person gave with the
// quarantine entry q goes before the one from CODEOWNERS.
const ownerSQL = `COALESCE(NULLIF(q.owner, ''), t.owner)`

// activeJoin joins the quarantine entry of test t that is in force at the
// time in its argument.
const activeJoin = ` LEFT JOIN quarantine q ON q.test_id = t.id AND (q.expires_at IS NULL OR q.expires_at > ?)`

// IngestResult reports what Ingest stored.
type IngestResult struct {
	RunID         int64
	Duplicate     bool
	Total, Failed int
	InfraExcluded bool
}

// Ingest appends one run and its results in a single transaction. The run is
// pending until a rescore covers it.
func (s *Store) Ingest(ctx context.Context, run Run, results []junit.Result) (IngestResult, error) {
	if run.IdemKey == "" {
		return IngestResult{}, errors.New("store: ingest: empty idempotency key")
	}
	if run.Suite == "" {
		return IngestResult{}, errors.New("store: ingest: empty suite")
	}
	if err := CheckNames(run); err != nil {
		return IngestResult{}, fmt.Errorf("store: ingest: %w", err)
	}
	results = junit.Combine(results)
	var res IngestResult
	failedOnce := 0
	for _, r := range results {
		if r.FailedAttempts > 0 {
			failedOnce++
		}
		if r.Outcome == junit.Skipped {
			continue
		}
		res.Total++
		if r.Outcome == junit.Failed {
			res.Failed++
		}
	}
	// An outage that ended before the retries is still an outage.
	res.InfraExcluded = score.InfraExcluded(res.Total, failedOnce)
	started := run.StartedAt.UnixMilli()
	errorIDs := errorIDs(results, res.InfraExcluded)
	now := time.Now().UnixMilli()

	err := s.tx(ctx, func(tx *transaction) error {
		res.Duplicate = false
		suiteID, err := ensureSuite(ctx, tx, run.Repo, run.Suite)
		if err != nil {
			return err
		}
		var commit any
		if !run.CommitTime.IsZero() {
			commit = run.CommitTime.UnixMilli()
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO runs
			(suite_id, sha, tree, branch, pr, ci_run_id, ci_job, ci_attempt, variant, total, failed,
			 infra_excluded, cancelled, started_at, commit_time, created_at, idem_key, duration_ms, runner)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (idem_key) DO NOTHING RETURNING id`,
			suiteID, run.SHA, run.Tree, run.Branch, run.PR, run.CIRunID, run.CIJob, run.CIAttempt, run.Variant,
			res.Total, res.Failed, res.InfraExcluded, run.Cancelled, started, commit, now, run.IdemKey, run.Duration.Milliseconds(), runners(results),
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO pending_runs (run_id) VALUES (?)`, res.RunID); err != nil {
			return fmt.Errorf("insert pending run: %w", err)
		}
		insert := insertResults
		if tx.postgres {
			insert = insertResultsPostgres
		}
		return insert(ctx, tx, suiteID, res.RunID, run, results, errorIDs, time.UnixMilli(now))
	})
	if err != nil {
		return IngestResult{}, fmt.Errorf("store: ingest: %w", err)
	}
	return res, nil
}

// runners lists the test runners that wrote the results.
func runners(results []junit.Result) string {
	seen := map[string]bool{}
	for _, r := range results {
		if r.Runner != "" {
			seen[r.Runner] = true
		}
	}
	return strings.Join(slices.Sorted(maps.Keys(seen)), ",")
}

func ensureSuite(ctx context.Context, tx *transaction, repo, suite string) (int64, error) {
	repoID, err := ensureRepo(ctx, tx, repo)
	if err != nil {
		return 0, err
	}
	id, err := ensureRow(ctx, tx, `SELECT id FROM suites WHERE repo_id = ? AND name = ?`,
		`INSERT INTO suites (repo_id, name) VALUES (?, ?) ON CONFLICT DO NOTHING`, repoID, suite)
	if err != nil {
		return 0, fmt.Errorf("suite: %w", err)
	}
	return id, nil
}

// ensureRow returns the id that find selects, inserting the row first if
// there is none. A row that exists is not written to, because in PostgreSQL
// that would make parallel uploads wait for each other.
func ensureRow(ctx context.Context, tx *transaction, find, insert string, args ...any) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, find, args...).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	if _, err := tx.ExecContext(ctx, insert, args...); err != nil {
		return 0, err
	}
	err = tx.QueryRowContext(ctx, find, args...).Scan(&id)
	return id, err
}

// sqliteBatch is how many rows one SQLite statement writes. The driver
// compiles a statement each time it runs, which takes longer than writing a
// row, but the time it needs for the arguments grows with their square.
const sqliteBatch = 50

// seenLongAgo matches tests whose times an upload has to change. Changing them
// with each upload took much of its time, so last_seen can be seenPause behind.
// But two different times mean that a test was seen more than once.
const (
	seenLongAgo = `last_seen <= ? OR first_seen > ? OR (first_seen = last_seen AND last_seen < ?)`
	seenPause   = time.Hour
)

// seenArgs are the arguments of seenLongAgo for a run that started then.
func seenArgs(started int64) []any {
	return []any{started - seenPause.Milliseconds(), started, started}
}

func insertResults(ctx context.Context, tx *transaction, suiteID, runID int64, run Run, results []junit.Result, errorIDs []string, now time.Time) error {
	started := run.StartedAt.UnixMilli()
	type row struct {
		hash, variant, errorID string
		id                     int64
		junit.Result
	}
	rows, failed := make([]row, len(results)), []row(nil)
	for i, r := range results {
		rows[i] = row{hash: identity.Hash(r.Classname, r.Name, r.IdentityFile), variant: JoinVariant(run.Variant, r.Variant), errorID: errorIDs[i], Result: r}
	}
	ids := make(map[string]int64, len(rows))
	// find adds the ids of those tests that match where to found.
	find := func(batch []row, found map[string]int64, where string, args ...any) error {
		if len(batch) == 0 {
			return nil
		}
		hashes := make([]string, len(batch))
		for i, r := range batch {
			hashes[i] = r.hash
		}
		in, list := anyOf(false, hashes)
		tests, err := tx.QueryContext(ctx, `SELECT key_hash, id FROM tests WHERE suite_id = ? AND key_hash `+in+where,
			slices.Concat([]any{suiteID}, list, args)...)
		if err != nil {
			return fmt.Errorf("find tests: %w", err)
		}
		return collectIDs(tests, found)
	}
	for batch := range slices.Chunk(rows, sqliteBatch) {
		var named, unnamed, old []row
		for _, r := range batch {
			if r.File != "" {
				named = append(named, r)
			} else {
				unnamed = append(unnamed, r)
			}
		}
		// A test can be in several batches, with a file in the last one only.
		keep := map[string]int64{}
		const unchanged = ` AND NOT (` + seenLongAgo + `)`
		if err := errors.Join(find(named, keep, unchanged+` AND file <> ''`, seenArgs(started)...), find(unnamed, keep, unchanged, seenArgs(started)...)); err != nil {
			return err
		}
		for _, r := range batch {
			if _, ok := keep[r.hash]; !ok {
				old = append(old, r)
			}
		}
		if len(old) > 0 {
			if err := insertRows(ctx, tx, `INSERT INTO tests (suite_id, key_hash, key, classname, name, file, first_seen, last_seen)`, old,
				func(r row) []any {
					return []any{suiteID, r.hash, r.Key, r.Classname, r.Name, r.File, started, started}
				},
				`ON CONFLICT (suite_id, key_hash) DO UPDATE SET
				last_seen = max(last_seen, excluded.last_seen),
				first_seen = min(first_seen, excluded.first_seen),
				file = CASE WHEN file = '' THEN excluded.file ELSE file END`); err != nil {
				return fmt.Errorf("upsert tests: %w", err)
			}
			if err := find(old, ids, ""); err != nil {
				return err
			}
		}
		maps.Copy(ids, keep)
		for i := range batch {
			batch[i].id = ids[batch[i].hash]
			if batch[i].FailedAttempts > 0 {
				failed = append(failed, batch[i])
			}
		}
		if err := insertRows(ctx, tx, `INSERT INTO results
			(run_id, test_id, variant, outcome, attempts, failed_attempts, duration_ms, failure_fp)`, batch, func(r row) []any {
			return []any{runID, r.id, r.variant, string(r.Outcome), r.Attempts, r.FailedAttempts, r.DurationMS, r.FailureFP}
		}, ""); err != nil {
			return fmt.Errorf("insert results: %w", err)
		}
	}

	for batch := range slices.Chunk(failed, sqliteBatch) {
		if err := insertRows(ctx, tx, `INSERT INTO failures (run_id, test_id, variant, red, muted, lost_ms, failure_fp)`, batch, func(r row) []any {
			return []any{runID, r.id, r.variant, r.Outcome == junit.Failed, false, lostMS(r.Result), r.FailureFP}
		}, ""); err != nil {
			return fmt.Errorf("insert failures: %w", err)
		}
	}
	samples := slices.DeleteFunc(failed, func(r row) bool { return r.Message == "" })
	for batch := range slices.Chunk(samples, sqliteBatch) {
		if err := insertRows(ctx, tx, `INSERT INTO failure_samples (test_id, run_id, created_at, failure_fp, error_id, message)`, batch, func(r row) []any {
			return []any{r.id, runID, started, r.FailureFP, r.errorID, r.Message}
		}, ""); err != nil {
			return fmt.Errorf("insert failure samples: %w", err)
		}
		tests := make([]int64, len(batch))
		for i, r := range batch {
			tests[i] = r.id
		}
		if err := pruneSamples(ctx, tx, tests); err != nil {
			return err
		}
	}

	for _, r := range rows {
		// Only failed tests come with an owner, so these are few.
		if o := run.owner(r.Key); o != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE tests SET owner = ? WHERE id = ? AND owner <> ?`, *o, r.id, *o); err != nil {
				return fmt.Errorf("update owner: %w", err)
			}
		}
	}
	return markMuted(ctx, tx, runID, now)
}

// insertRows inserts all rows with one statement. values returns the columns
// of a row.
func insertRows[T any](ctx context.Context, tx *transaction, insert string, rows []T, values func(T) []any, onConflict string) error {
	var args []any
	for _, r := range rows {
		args = append(args, values(r)...)
	}
	one := "(?" + strings.Repeat(", ?", len(args)/len(rows)-1) + ")"
	_, err := tx.ExecContext(ctx, insert+" VALUES "+one+strings.Repeat(", "+one, len(rows)-1)+" "+onConflict, args...)
	return err
}

// pruneSamples deletes all but the newest failure samples of some tests.
func pruneSamples(ctx context.Context, tx *transaction, tests []int64) error {
	in, args := anyOf(tx.postgres, tests)
	if _, err := tx.ExecContext(ctx, `DELETE FROM failure_samples WHERE id IN (
		SELECT id FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY test_id ORDER BY created_at DESC, id DESC) AS n
			FROM failure_samples WHERE test_id `+in+`) s WHERE n > ?)`, append(args, samplesPerTest)...); err != nil {
		return fmt.Errorf("prune failure samples: %w", err)
	}
	return nil
}

// maxName bounds names. PostgreSQL refuses index entries above 2.7 KB, and
// scoring holds the branches of all recent runs in memory.
const maxName = 1000

// CheckNames returns an error when a name in run is too long to store.
func CheckNames(run Run) error {
	for _, n := range [][2]string{
		{"repository", run.Repo}, {"suite", run.Suite}, {"commit", run.SHA}, {"tree", run.Tree}, {"variant", run.Variant},
		{"branch", run.Branch}, {"CI run", run.CIRunID}, {"CI job", run.CIJob},
	} {
		if len(n[1]) > maxName {
			return fmt.Errorf("the %s name is longer than %d bytes", n[0], maxName)
		}
	}
	return nil
}

// JoinVariant combines a run-level variant (an OS from a CI matrix) with a
// report-level one (a Playwright project). A joined name that is too long
// to index is cut and ends in a hash, so that it stays distinct.
func JoinVariant(run, result string) string {
	joined := run + "/" + result
	switch {
	case run == "":
		joined = result
	case result == "":
		joined = run
	}
	if len(joined) > maxName {
		sum := sha256.Sum256([]byte(joined))
		joined = strings.ToValidUTF8(joined[:maxName/2], "") + "~" + hex.EncodeToString(sum[:8])
	}
	return joined
}

// Retain deletes results and runs that started before cutoff, batch rows at
// a time so the writer lock is held briefly. Status, quarantine and audit
// rows are kept. It returns the number of results deleted.
func (s *Store) Retain(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = 10_000
	}
	c := cutoff.UnixMilli()
	var old bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE started_at < ?)`, c).Scan(&old); err != nil {
		return 0, fmt.Errorf("store: retain runs: %w", err)
	}
	if old {
		if err := s.SetLastRun(ctx, deletedBefore, cutoff); err != nil {
			return 0, err
		}
	}
	row := "rowid"
	if s.db.postgres {
		row = "ctid"
	}
	var total int64
	for _, table := range []string{"results", "failures"} {
		for {
			res, err := s.exec(ctx, `DELETE FROM `+table+` WHERE `+row+` IN (
				SELECT r.`+row+` FROM `+table+` r JOIN runs ru ON ru.id = r.run_id
				WHERE ru.started_at < ? LIMIT ?)`, c, batch)
			if err != nil {
				return total, fmt.Errorf("store: retain %s: %w", table, err)
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				break
			}
			if table == "results" {
				total += n
			}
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
	// Listed first: a run uploaded from here on may be missing from what the
	// rescore reads.
	pending, err := s.PendingRuns(ctx)
	if err != nil {
		return 0, err
	}
	n, err := s.rescore(ctx, now, cfg, protected, nil)
	if err != nil {
		return n, err
	}
	return n, s.clearPending(ctx, pending)
}

// RescoreRuns re-evaluates the tests that have results in the given runs,
// which keeps states fresh between full rescores. It leaves out HEALTHY
// tests without a failure: one more pass cannot change their state, and they
// are nearly all of the results. Their run counts wait for the full rescore.
func (s *Store) RescoreRuns(ctx context.Context, runIDs []int64, now time.Time, cfg score.Config, protected Protected) (int, error) {
	total := 0
	for batch := range slices.Chunk(runIDs, maxRunIDs) {
		n, err := s.rescore(ctx, now, cfg, protected, batch)
		if err != nil {
			return total, err
		}
		if err := s.clearPending(ctx, batch); err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// clockSkew is how far the clock of the machine that stored a run may be
// ahead of the one that scores it. Without it the run would count as scored
// although its results were left out.
const clockSkew = 5 * time.Minute

func (s *Store) rescore(ctx context.Context, now time.Time, cfg score.Config, protected Protected, runIDs []int64) (int, error) {
	// subset limits the tests; empty means all.
	subset, subArgs := "", []any(nil)
	if runIDs != nil {
		tests, err := s.testsToScore(ctx, runIDs)
		if err != nil || len(tests) == 0 {
			return 0, err
		}
		in, list, err := among(s.db.postgres, tests)
		if err != nil {
			return 0, err
		}
		subset, subArgs = ` AND test_id `+in, []any{list}
	}
	prev, err := s.loadStatuses(ctx, subset, subArgs)
	if err != nil {
		return 0, err
	}
	runs, first, err := s.runsBetween(ctx, now.Add(-cfg.Window), now.Add(clockSkew), protected, runIDs)
	if err != nil {
		return 0, err
	}
	next := map[statusKey]score.Status{}
	flakes := map[statusKey]map[string]int{}
	broken := map[statusKey]map[string]bool{}
	var obs []score.Observation
	// Most tests of a suite have the same runs and never fail, so they have the
	// same status, except for what depends on the one before.
	passing := map[string]score.Status{}
	err = s.histories(ctx, first, subset, subArgs, func(k statusKey, history []byte) error {
		var p *score.Status
		if st, ok := prev[k]; ok {
			p = &st
		}
		if st, ok := passing[string(history)]; ok && (p == nil || p.State != score.Flaky) {
			next[k] = st.Following(p, now)
			return nil
		}
		var failed bool
		var err error
		if obs, failed, err = readHistory(obs[:0], history, runs); err != nil || len(obs) == 0 {
			return err
		}
		next[k] = score.Evaluate(obs, p, now, cfg)
		if !failed {
			if p == nil || p.State != score.Flaky {
				if len(passing) == maxPassing {
					clear(passing)
				}
				passing[string(history)] = next[k]
			}
			return nil
		}
		if f := score.Flakes(obs, next[k], now, cfg); len(f) > 0 {
			flakes[k] = f
		}
		if b := score.BrokenBefore(obs, next[k], now, cfg); len(b) > 0 {
			broken[k] = b
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for k, p := range prev {
		if _, ok := next[k]; !ok {
			next[k] = score.Evaluate(nil, &p, now, cfg)
		}
	}
	if err := s.writeStatuses(ctx, next, now); err != nil {
		return 0, err
	}
	if err := s.learnEvidence(ctx, flakes); err != nil {
		return 0, err
	}
	if err := s.writeCauses(ctx, runs, first, subset, subArgs, flakes, broken); err != nil {
		return 0, err
	}
	return len(next), nil
}

// maxPassing bounds how many different histories rescore remembers. Tests are
// read in the order in which they were first seen, so those of one suite and
// its variants mostly follow each other.
const maxPassing = 16

// histories calls fn with the results of each test and variant from the run
// first on: the run IDs separated by commas, each with "/attempts/failed"
// unless it is one attempt that passed. history is valid until fn returns.
func (s *Store) histories(ctx context.Context, first int64, subset string, subArgs []any, fn func(k statusKey, history []byte) error) error {
	query := `SELECT test_id, variant, run_id, attempts, failed_attempts FROM results
		WHERE run_id >= ?` + subset + ` ORDER BY test_id, variant, run_id`
	if !s.db.postgres {
		// Each row that leaves SQLite costs more than reading it, and there are
		// millions.
		query = `SELECT test_id, variant, group_concat(CASE WHEN attempts = 1 AND failed_attempts = 0 THEN run_id
				ELSE run_id || '/' || attempts || '/' || failed_attempts END)
			FROM results WHERE run_id >= ?` + subset + ` GROUP BY test_id, variant`
	}
	rows, err := s.db.QueryContext(ctx, query, append([]any{first}, subArgs...)...)
	if err != nil {
		return fmt.Errorf("store: rescore query: %w", err)
	}
	defer rows.Close()
	var (
		cur     statusKey
		history []byte
	)
	for rows.Next() {
		var k statusKey
		if !s.db.postgres {
			var text sql.RawBytes
			if err := rows.Scan(&k.testID, &k.variant, &text); err != nil {
				return fmt.Errorf("store: rescore scan: %w", err)
			}
			if err := fn(k, text); err != nil {
				return err
			}
			continue
		}
		var run, attempts, failed int64
		if err := rows.Scan(&k.testID, &k.variant, &run, &attempts, &failed); err != nil {
			return fmt.Errorf("store: rescore scan: %w", err)
		}
		if len(history) > 0 && k != cur {
			if err := fn(cur, history); err != nil {
				return err
			}
			history = history[:0]
		}
		if cur = k; len(history) > 0 {
			history = append(history, ',')
		}
		history = strconv.AppendInt(history, run, 10)
		if attempts != 1 || failed != 0 {
			history = strconv.AppendInt(append(history, '/'), attempts, 10)
			history = strconv.AppendInt(append(history, '/'), failed, 10)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: rescore rows: %w", err)
	}
	if len(history) > 0 {
		return fn(cur, history)
	}
	return nil
}

// readHistory appends what histories found to obs, without runs that are not
// in runs, and reports whether an attempt failed.
func readHistory(obs []score.Observation, history []byte, runs map[int64]score.Observation) ([]score.Observation, bool, error) {
	anyFailed := false
	for entry := range bytes.SplitSeq(history, []byte{','}) {
		id, counts, more := bytes.Cut(entry, []byte{'/'})
		run, err := strconv.ParseInt(string(id), 10, 64)
		attempts, failed := 1, 0
		if more && err == nil {
			a, f, _ := bytes.Cut(counts, []byte{'/'})
			if attempts, err = strconv.Atoi(string(a)); err == nil {
				failed, err = strconv.Atoi(string(f))
			}
		}
		if err != nil {
			return nil, false, fmt.Errorf("store: read history: %w", err)
		}
		if o, ok := runs[run]; ok {
			o.Attempts, o.FailedAttempts = attempts, failed
			obs = append(obs, o)
			anyFailed = anyFailed || failed > 0
		}
	}
	return obs, anyFailed, nil
}

// testsToScore lists the tests in the given runs, except those that are
// HEALTHY and have no failure.
func (s *Store) testsToScore(ctx context.Context, runIDs []int64) ([]int64, error) {
	if len(runIDs) == 0 {
		return nil, nil
	}
	in, args := anyOf(s.db.postgres, runIDs)
	// The tests that ever failed are listed once. Looking for a failure of each
	// result makes SQLite read the history of its test again and again.
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT r.test_id FROM results r WHERE r.run_id `+in+` AND (
		r.test_id IN (SELECT test_id FROM failures)
		OR NOT EXISTS (SELECT 1 FROM test_status h WHERE h.test_id = r.test_id AND h.variant = r.variant AND h.state = 'HEALTHY'))`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: tests to score: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan test to score: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// runsBetween returns what scoring needs to know about the runs that started
// in a period, by id, and the lowest of these ids. Unless suitesOf is empty,
// it leaves out suites that none of these runs belongs to.
func (s *Store) runsBetween(ctx context.Context, from, to time.Time, protected Protected, suitesOf []int64) (map[int64]score.Observation, int64, error) {
	where, args := "", []any{maxName, from.UnixMilli(), to.UnixMilli()}
	if len(suitesOf) > 0 {
		in, ids := anyOf(s.db.postgres, suitesOf)
		where, args = ` AND suite_id IN (SELECT suite_id FROM runs WHERE id `+in+`)`, append(args, ids...)
	}
	// Older versions stored branches of any length.
	rows, err := s.db.QueryContext(ctx, `SELECT id, suite_id, sha, tree, substr(branch, 1, ?), pr, started_at, commit_time, infra_excluded, cancelled
		FROM runs WHERE started_at >= ? AND started_at <= ?`+where, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: runs to score: %w", err)
	}
	defer rows.Close()
	runs, first := map[int64]score.Observation{}, int64(math.MaxInt64)
	// Not every upload of a commit knows its tree. Suites are kept apart, so
	// that an upload cannot change what a commit of another repository means.
	type commitOf struct {
		suite int64
		sha   string
	}
	commits, trees := map[int64]commitOf{}, map[commitOf]string{}
	for rows.Next() {
		var (
			o           score.Observation
			id, started int64
			pr          int
			commit      sql.NullInt64
			c           commitOf
		)
		if err := rows.Scan(&id, &c.suite, &o.SHA, &o.Tree, &o.Branch, &pr, &started, &commit, &o.InfraExcluded, &o.Cancelled); err != nil {
			return nil, 0, fmt.Errorf("store: scan run to score: %w", err)
		}
		o.RunID = strconv.FormatInt(id, 10)
		o.Protected = protected(o.Branch, pr)
		o.Time = time.UnixMilli(started).UTC()
		if commit.Valid {
			o.CommitTime = time.UnixMilli(commit.Int64).UTC()
		}
		runs[id], first = o, min(first, id)
		c.sha = o.SHA
		if commits[id] = c; o.Tree != "" && o.SHA != "" {
			trees[c] = o.Tree
		}
	}
	for id, c := range commits {
		o := runs[id]
		o.Tree = cmp.Or(o.Tree, trees[c])
		runs[id] = o
	}
	return runs, first, rows.Err()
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

const statusConflict = `ON CONFLICT (test_id, variant) DO UPDATE SET
	state = excluded.state, score = excluded.score, rank = excluded.rank, runs = excluded.runs,
	red_runs = excluded.red_runs, commits = excluded.commits, mixed_commits = excluded.mixed_commits,
	flips = excluded.flips, last_evidence = excluded.last_evidence, since = excluded.since,
	updated_at = excluded.updated_at`

func (s *Store) writeStatusBatch(ctx context.Context, keys []statusKey, next map[statusKey]score.Status, now time.Time) error {
	return s.tx(ctx, func(tx *transaction) error {
		if tx.postgres {
			return writeStatusesPostgres(ctx, tx, keys, next, now)
		}
		for batch := range slices.Chunk(keys, sqliteBatch) {
			if err := insertRows(ctx, tx, `INSERT INTO test_status
				(test_id, variant, state, score, rank, runs, red_runs, commits, mixed_commits, flips, last_evidence, since, updated_at)`, batch,
				func(k statusKey) []any {
					st := next[k]
					var last any
					if !st.LastEvidence.IsZero() {
						last = st.LastEvidence.UnixMilli()
					}
					return []any{k.testID, k.variant, string(st.State), st.Score, st.Rank, st.Runs,
						st.RedRuns, st.Commits, st.MixedCommits, st.Flips, last, st.Since.UnixMilli(), now.UnixMilli()}
				}, statusConflict); err != nil {
				return fmt.Errorf("store: write statuses: %w", err)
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
	Owner       string `json:"owner,omitempty"`
	Variant     string `json:"variant,omitempty"`
	LastFailure string `json:"last_failure,omitempty"`
	// Cost is nil when it is not known: older servers do not send it.
	*Cost
	// Quarantine is the mode of the quarantine entry in force, if any.
	Quarantine string `json:"quarantine,omitempty"`
	score.Status
}
