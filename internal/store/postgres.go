package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// pgBatch is how many rows one PostgreSQL statement writes. A round trip per
// row would make an upload as slow as the network is far.
const pgBatch = 2000

// pgTest is a test as one upload saw it.
type pgTest struct {
	hash string
	junit.Result
}

// insertResultsPostgres does what insertResults does, with a few large
// statements. It changes rows that parallel uploads of the same suite also
// change only at the end, and in a fixed order, so that uploads hardly wait
// for each other.
func insertResultsPostgres(ctx context.Context, tx *transaction, suiteID, runID int64, run Run, results []junit.Result, now time.Time) error {
	touched, err := appendResults(ctx, tx, suiteID, runID, run, results)
	if err != nil {
		return err
	}
	// Before touchTests, because other uploads wait for all that comes after.
	if err := markMuted(ctx, tx, runID, now); err != nil {
		return err
	}
	return touchTests(ctx, tx, run, touched)
}

// touched is what appendResults leaves for touchTests to do.
type touched struct {
	tests []pgTest
	ids   map[string]int64 // by hash
	// failed holds the tests that got a failure sample.
	failed map[int64]bool
}

// appendResults only adds rows: tests that are new, results, failures and
// failure samples.
func appendResults(ctx context.Context, tx *transaction, suiteID, runID int64, run Run, results []junit.Result) (touched, error) {
	var none touched
	hashes := make([]string, len(results))
	byHash := map[string]junit.Result{}
	for i, r := range results {
		hashes[i] = identity.Hash(r.Classname, r.Name, r.IdentityFile)
		if first, ok := byHash[hashes[i]]; !ok || first.File == "" {
			byHash[hashes[i]] = r
		}
	}
	tests := make([]pgTest, 0, len(byHash))
	for _, h := range slices.Sorted(maps.Keys(byHash)) {
		tests = append(tests, pgTest{h, byHash[h]})
	}
	ids := make(map[string]int64, len(tests))
	for batch := range slices.Chunk(tests, pgBatch) {
		if err := ensureTests(ctx, tx, suiteID, run, batch, ids); err != nil {
			return none, err
		}
	}

	type row struct {
		id int64
		junit.Result
	}
	rows := make([]row, len(results))
	for i, r := range results {
		rows[i] = row{ids[hashes[i]], r}
	}
	for batch := range slices.Chunk(rows, pgBatch) {
		var (
			testIDs, durations     []int64
			attempts, failed       []int32
			variants, outs, prints []string
		)
		for _, r := range batch {
			testIDs = append(testIDs, r.id)
			variants = append(variants, JoinVariant(run.Variant, r.Variant))
			outs = append(outs, string(r.Outcome))
			attempts = append(attempts, int32(r.Attempts))
			failed = append(failed, int32(r.FailedAttempts))
			durations = append(durations, r.DurationMS)
			prints = append(prints, r.FailureFP)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO results
				(run_id, test_id, variant, outcome, attempts, failed_attempts, duration_ms, failure_fp)
			SELECT ?, u.* FROM unnest(?::bigint[], ?::text[], ?::text[], ?::int[], ?::int[], ?::bigint[], ?::text[]) AS u`,
			runID, testIDs, variants, outs, attempts, failed, durations, prints); err != nil {
			return none, fmt.Errorf("insert results: %w", err)
		}
	}

	rows = slices.DeleteFunc(rows, func(r row) bool { return r.FailedAttempts == 0 })
	for batch := range slices.Chunk(rows, pgBatch) {
		var (
			testIDs          []int64
			variants, prints []string
			red              []bool
			lost             []float64
		)
		for _, r := range batch {
			testIDs = append(testIDs, r.id)
			variants = append(variants, JoinVariant(run.Variant, r.Variant))
			red = append(red, r.Outcome == junit.Failed)
			lost = append(lost, lostMS(r.Result))
			prints = append(prints, r.FailureFP)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO failures (run_id, muted, test_id, variant, red, lost_ms, failure_fp)
			SELECT ?, FALSE, u.* FROM unnest(?::bigint[], ?::text[], ?::boolean[], ?::float8[], ?::text[]) AS u`,
			runID, testIDs, variants, red, lost, prints); err != nil {
			return none, fmt.Errorf("insert failures: %w", err)
		}
	}

	rows = slices.DeleteFunc(rows, func(r row) bool { return r.Message == "" })
	started := run.StartedAt.UnixMilli()
	// Messages are up to 4 KB, so these batches are smaller.
	for batch := range slices.Chunk(rows, pgBatch/4) {
		var (
			testIDs          []int64
			prints, messages []string
		)
		for _, r := range batch {
			testIDs = append(testIDs, r.id)
			prints = append(prints, r.FailureFP)
			messages = append(messages, r.Message)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO failure_samples (test_id, run_id, created_at, failure_fp, message)
			SELECT u.id, ?, ?, u.fp, u.message
			FROM unnest(?::bigint[], ?::text[], ?::text[]) WITH ORDINALITY AS u(id, fp, message, n) ORDER BY u.n`,
			runID, started, testIDs, prints, messages); err != nil {
			return none, fmt.Errorf("insert failure samples: %w", err)
		}
	}

	failed := map[int64]bool{}
	for _, r := range rows {
		failed[r.id] = true
	}
	return touched{tests, ids, failed}, nil
}

// touchTests updates when the tests were seen and drops old failure samples.
// Other uploads of these tests wait from here until the transaction ends.
func touchTests(ctx context.Context, tx *transaction, run Run, done touched) error {
	started := run.StartedAt.UnixMilli()
	for batch := range slices.Chunk(done.tests, pgBatch) {
		var (
			testIDs []int64
			files   []string
			owners  []*string
		)
		for _, t := range batch {
			testIDs = append(testIDs, done.ids[t.hash])
			files = append(files, t.File)
			owners = append(owners, run.owner(t.Key))
		}
		if _, err := tx.ExecContext(ctx, `WITH seen AS (
				SELECT t.id, u.file, u.owner FROM tests t JOIN unnest(?::bigint[], ?::text[], ?::text[]) AS u(id, file, owner) ON u.id = t.id
				WHERE t.last_seen < ? OR t.first_seen > ? OR (t.file = '' AND u.file <> '') OR t.owner <> u.owner
				ORDER BY t.key_hash FOR NO KEY UPDATE OF t)
			UPDATE tests t SET last_seen = GREATEST(t.last_seen, ?), first_seen = LEAST(t.first_seen, ?),
				file = CASE WHEN t.file = '' THEN seen.file ELSE t.file END, owner = COALESCE(seen.owner, t.owner)
			FROM seen WHERE t.id = seen.id`, testIDs, files, owners, started, started, started, started); err != nil {
			return fmt.Errorf("update tests: %w", err)
		}
	}
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(done.failed)), pgBatch) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM failure_samples WHERE id IN (
			SELECT id FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY test_id ORDER BY created_at DESC, id DESC) AS n
				FROM failure_samples WHERE test_id = ANY(?::bigint[])) s WHERE n > ?)`, batch, samplesPerTest); err != nil {
			return fmt.Errorf("prune failure samples: %w", err)
		}
	}
	return nil
}

// ensureTests adds the ids of tests to ids, inserting the ones that are new.
// Rows that exist are only read: an upsert would lock them until the
// transaction ends.
func ensureTests(ctx context.Context, tx *transaction, suiteID int64, run Run, tests []pgTest, ids map[string]int64) error {
	find := func(hashes []string) error {
		rows, err := tx.QueryContext(ctx, `SELECT key_hash, id FROM tests WHERE suite_id = ? AND key_hash = ANY(?::text[])`, suiteID, hashes)
		if err != nil {
			return fmt.Errorf("find tests: %w", err)
		}
		return collectIDs(rows, ids)
	}
	hashes := make([]string, len(tests))
	for i, t := range tests {
		hashes[i] = t.hash
	}
	if err := find(hashes); err != nil {
		return err
	}
	var missing, keys, classnames, names, files []string
	for _, t := range tests {
		if _, ok := ids[t.hash]; ok {
			continue
		}
		missing = append(missing, t.hash)
		keys = append(keys, t.Key)
		classnames = append(classnames, t.Classname)
		names = append(names, t.Name)
		files = append(files, t.File)
	}
	if len(missing) == 0 {
		return nil
	}
	started := run.StartedAt.UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO tests (suite_id, key_hash, key, classname, name, file, first_seen, last_seen)
		SELECT ?, u.hash, u.key, u.classname, u.name, u.file, ?, ?
		FROM unnest(?::text[], ?::text[], ?::text[], ?::text[], ?::text[]) AS u(hash, key, classname, name, file)
		ORDER BY u.hash COLLATE "C"
		ON CONFLICT (suite_id, key_hash) DO NOTHING`,
		suiteID, started, started, missing, keys, classnames, names, files); err != nil {
		return fmt.Errorf("insert tests: %w", err)
	}
	// Read again instead of RETURNING, which leaves out the tests that a
	// parallel upload inserted first.
	return find(missing)
}

func collectIDs(rows *sql.Rows, ids map[string]int64) error {
	defer rows.Close()
	for rows.Next() {
		var (
			hash string
			id   int64
		)
		if err := rows.Scan(&hash, &id); err != nil {
			return fmt.Errorf("scan test id: %w", err)
		}
		ids[hash] = id
	}
	return rows.Err()
}

// writeStatusesPostgres upserts one batch of statuses.
func writeStatusesPostgres(ctx context.Context, tx *transaction, keys []statusKey, next map[statusKey]score.Status, now time.Time) error {
	slices.SortFunc(keys, func(a, b statusKey) int {
		return cmp.Or(cmp.Compare(a.testID, b.testID), cmp.Compare(a.variant, b.variant))
	})
	var (
		ids, runs, red, commits, mixed, flips, since []int64
		variants, states                             []string
		scores, ranks                                []float64
		last                                         []*int64
	)
	for _, k := range keys {
		st := next[k]
		ids = append(ids, k.testID)
		variants = append(variants, k.variant)
		states = append(states, string(st.State))
		scores = append(scores, st.Score)
		ranks = append(ranks, st.Rank)
		runs = append(runs, int64(st.Runs))
		red = append(red, int64(st.RedRuns))
		commits = append(commits, int64(st.Commits))
		mixed = append(mixed, int64(st.MixedCommits))
		flips = append(flips, int64(st.Flips))
		since = append(since, st.Since.UnixMilli())
		var at *int64
		if !st.LastEvidence.IsZero() {
			ms := st.LastEvidence.UnixMilli()
			at = &ms
		}
		last = append(last, at)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO test_status
			(test_id, variant, state, score, rank, runs, red_runs, commits, mixed_commits, flips, last_evidence, since, updated_at)
		SELECT u.*, ? FROM unnest(?::bigint[], ?::text[], ?::text[], ?::float8[], ?::float8[], ?::bigint[], ?::bigint[],
			?::bigint[], ?::bigint[], ?::bigint[], ?::bigint[], ?::bigint[]) AS u
		`+statusConflict,
		now.UnixMilli(), ids, variants, states, scores, ranks, runs, red, commits, mixed, flips, last, since)
	if err != nil {
		return fmt.Errorf("store: write statuses: %w", err)
	}
	return nil
}
