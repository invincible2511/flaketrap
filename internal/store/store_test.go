package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), testdb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func (d *database) Exec(query string, args ...any) (sql.Result, error) {
	return d.ExecContext(context.Background(), query, args...)
}

func (d *database) QueryRow(query string, args ...any) *sql.Row {
	return d.QueryRowContext(context.Background(), query, args...)
}

func res(key string, out junit.Outcome, attempts, failed int, msg string) junit.Result {
	r := junit.Result{Key: "c::" + key, Classname: "c", Name: key, Outcome: out,
		Attempts: attempts, FailedAttempts: failed, Message: msg}
	if failed > 0 {
		r.FailureFP = junit.Fingerprint(msg)
	}
	return r
}

func run(i int, sha string) Run {
	return Run{Repo: "o/r", Suite: "api", SHA: sha, Branch: "main",
		StartedAt: t0.Add(time.Duration(i) * time.Hour), IdemKey: fmt.Sprintf("k%d", i)}
}

func count(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := testdb.New(t)
	glob := "migrations/*.sql"
	if IsPostgres(db) {
		glob = "migrations/postgres/*.sql"
	}
	files, err := fs.Glob(migrations, glob)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := Open(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		n := count(t, s, "schema_migrations")
		s.Close()
		if n != len(files) {
			t.Fatalf("schema_migrations has %d rows, want %d", n, len(files))
		}
	}
}

func TestIngestIsIdempotentAndAppendOnly(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	rs := []junit.Result{
		res("a", junit.Passed, 1, 0, ""),
		res("b", junit.Failed, 2, 2, "boom"),
		res("c", junit.Skipped, 0, 0, ""),
	}
	first, err := s.Ingest(ctx, run(1, "s1"), rs)
	if err != nil {
		t.Fatal(err)
	}
	if first.Duplicate || first.Total != 2 || first.Failed != 1 || first.InfraExcluded {
		t.Fatalf("first = %+v", first)
	}
	again, err := s.Ingest(ctx, run(1, "s1"), rs)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Duplicate || again.RunID != first.RunID {
		t.Fatalf("again = %+v", again)
	}
	if n := count(t, s, "runs"); n != 1 {
		t.Errorf("runs = %d", n)
	}
	if n := count(t, s, "results"); n != 3 {
		t.Errorf("results = %d", n)
	}
	if n := count(t, s, "tests"); n != 3 {
		t.Errorf("tests = %d", n)
	}
	if _, err := s.Ingest(ctx, run(2, "s2"), rs); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "tests"); n != 3 {
		t.Errorf("tests after second run = %d, identity must be stable", n)
	}
}

func TestIngestValidates(t *testing.T) {
	s := open(t)
	if _, err := s.Ingest(context.Background(), Run{Suite: "api"}, nil); err == nil {
		t.Error("want error for empty idempotency key")
	}
	if _, err := s.Ingest(context.Background(), Run{IdemKey: "k"}, nil); err == nil {
		t.Error("want error for empty suite")
	}
	if _, err := s.Ingest(context.Background(), Run{Suite: "api", IdemKey: "k", Branch: strings.Repeat("b", maxName+1)}, nil); err == nil {
		t.Error("want error for an endless branch name")
	}
}

func TestIngestMarksInfraFailures(t *testing.T) {
	s := open(t)
	var rs []junit.Result
	for i := range 10 {
		out, failed := junit.Failed, 1
		if i < 2 {
			out, failed = junit.Passed, 0
		}
		rs = append(rs, res(fmt.Sprint(i), out, 1, failed, ""))
	}
	got, err := s.Ingest(context.Background(), run(1, "s"), rs)
	if err != nil {
		t.Fatal(err)
	}
	if !got.InfraExcluded {
		t.Fatalf("got %+v, want infra excluded", got)
	}
	// The outage was over when the tests ran again.
	for i := range rs {
		rs[i].Outcome, rs[i].Attempts = junit.Passed, 2
	}
	if got, err = s.Ingest(context.Background(), run(2, "t"), rs); err != nil || !got.InfraExcluded || got.Failed != 0 {
		t.Fatalf("after a rerun: %+v, %v; want infra excluded", got, err)
	}
}

func TestFailureSamplesAreCapped(t *testing.T) {
	s := open(t)
	for i := range 8 {
		if _, err := s.Ingest(context.Background(), run(i, fmt.Sprint(i)),
			[]junit.Result{res("a", junit.Failed, 1, 1, fmt.Sprintf("msg %d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, "failure_samples"); n != samplesPerTest {
		t.Fatalf("samples = %d, want %d", n, samplesPerTest)
	}
	var newest string
	if err := s.db.QueryRow(`SELECT message FROM failure_samples ORDER BY created_at DESC LIMIT 1`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if newest != "msg 7" {
		t.Errorf("newest sample = %q", newest)
	}
}

func TestRescoreAndStatuses(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i := range 6 {
		flaky := res("flaky", junit.Passed, 1, 0, "")
		if i%2 == 0 {
			flaky = res("flaky", junit.Passed, 2, 1, "timeout")
		}
		rs := []junit.Result{
			flaky,
			res("broken", junit.Failed, 1, 1, "500"),
			res("fine", junit.Passed, 1, 0, ""),
		}
		r := run(i, fmt.Sprintf("sha%d", i))
		r.Variant = "linux"
		if _, err := s.Ingest(ctx, r, rs); err != nil {
			t.Fatal(err)
		}
	}
	now := t0.Add(24 * time.Hour)
	n, err := s.Rescore(ctx, now, score.DefaultConfig(), ProtectedBranches([]string{"main"}))
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("rescored %d, want 3", n)
	}
	got, err := s.Statuses(ctx, Filter{Suite: "api", States: []score.State{score.Flaky, score.Broken}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]TestStatus{}
	for _, ts := range got {
		states[ts.Name] = ts
	}
	if len(got) != 2 || states["flaky"].State != score.Flaky || states["broken"].State != score.Broken {
		t.Fatalf("statuses = %+v", got)
	}
	if st := states["flaky"]; st.MixedCommits != 3 || st.Variant != "linux" || st.LastFailure != "timeout" || st.Key != "c::flaky" {
		t.Errorf("flaky evidence = %+v", st)
	}

	// A second rescore keeps since for unchanged states.
	if _, err := s.Rescore(ctx, now.Add(time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	again, _ := s.Statuses(ctx, Filter{States: []score.State{score.Flaky}}, t0)
	if len(again) != 1 || !again[0].Since.Equal(states["flaky"].Since) {
		t.Errorf("since changed: %+v", again)
	}
	none, _ := s.Statuses(ctx, Filter{Suite: "other"}, t0)
	if len(none) != 0 {
		t.Errorf("suite filter leaked %d rows", len(none))
	}

	// With no runs for longer than the window, a deleted or renamed test
	// must not stay FLAKY forever.
	if _, err := s.Rescore(ctx, now.Add(30*24*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	stale, _ := s.Statuses(ctx, Filter{States: []score.State{score.Flaky, score.Broken}}, t0)
	if len(stale) != 0 {
		t.Errorf("tests without runs kept their state: %+v", stale)
	}
	inactive, _ := s.Statuses(ctx, Filter{States: []score.State{score.Inactive}}, t0)
	if len(inactive) != 3 {
		t.Errorf("inactive = %d, want 3", len(inactive))
	}
}

func TestSuiteNameIsScopedByRepo(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i, repo := range []string{"acme/web", "acme/billing"} {
		r := run(i, "s")
		r.Repo = repo
		out := junit.Passed
		if i == 1 {
			out = junit.Failed
		}
		if _, err := s.Ingest(ctx, r, []junit.Result{res("a", out, 1, boolInt(i == 1), "")}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, "tests"); n != 2 {
		t.Fatalf("tests = %d, want one per repo", n)
	}
	var suites int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT suite_id) FROM tests`).Scan(&suites); err != nil {
		t.Fatal(err)
	}
	if suites != 2 {
		t.Errorf("tests span %d suites, want 2", suites)
	}
}

func TestFileIsPartOfIdentityWhenClassnameIsEmpty(t *testing.T) {
	s := open(t)
	rs := []junit.Result{
		{Key: "a.test.js::t", Name: "t", File: "a.test.js", IdentityFile: "a.test.js", Outcome: junit.Passed, Attempts: 1},
		{Key: "b.test.js::t", Name: "t", File: "b.test.js", IdentityFile: "b.test.js", Outcome: junit.Failed, Attempts: 1, FailedAttempts: 1},
	}
	if _, err := s.Ingest(context.Background(), run(1, "s"), rs); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "tests"); n != 2 {
		t.Fatalf("tests = %d, want 2", n)
	}
}

func TestConcurrentIngest(t *testing.T) {
	db := testdb.New(t)
	var stores []*Store
	for range 2 {
		s, err := Open(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores = append(stores, s)
	}
	const n = 16
	errs := make(chan error, n)
	dups := make(chan bool, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := run(i, fmt.Sprint(i))
			if i%2 == 0 {
				r.IdemKey = "same"
			}
			got, err := stores[i%2].Ingest(context.Background(), r, []junit.Result{
				res("a", junit.Passed, 1, 0, ""), res("b", junit.Failed, 1, 1, "x"),
			})
			errs <- err
			dups <- got.Duplicate
		}()
	}
	wg.Wait()
	close(errs)
	close(dups)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ingest: %v", err)
		}
	}
	duplicates := 0
	for d := range dups {
		if d {
			duplicates++
		}
	}
	if duplicates != n/2-1 {
		t.Errorf("duplicates = %d, want %d", duplicates, n/2-1)
	}
	if got := count(t, stores[0], "runs"); got != n/2+1 {
		t.Errorf("runs = %d, want %d", got, n/2+1)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestRetain(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i := range 5 {
		if _, err := s.Ingest(ctx, run(i*24, fmt.Sprint(i)), []junit.Result{
			res("a", junit.Failed, 1, 1, "x"), res("b", junit.Passed, 1, 0, ""),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Rescore(ctx, t0.Add(5*24*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.Retain(ctx, t0.Add(3*24*time.Hour), 3)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 6 {
		t.Errorf("deleted %d results, want 6", deleted)
	}
	if n := count(t, s, "runs"); n != 2 {
		t.Errorf("runs = %d, want 2", n)
	}
	if n := count(t, s, "test_status"); n != 2 {
		t.Errorf("test_status = %d, must be kept", n)
	}
}

func TestProtectedBranches(t *testing.T) {
	p := ProtectedBranches([]string{"main", "release/*"})
	tests := []struct {
		branch string
		pr     int
		want   bool
	}{
		{"main", 0, true}, {"release/1.2", 0, true}, {"main", 7, false}, {"feature", 0, false},
	}
	for _, tt := range tests {
		if got := p(tt.branch, tt.pr); got != tt.want {
			t.Errorf("p(%q, %d) = %v", tt.branch, tt.pr, got)
		}
	}
}

func TestJoinVariant(t *testing.T) {
	for _, tt := range [][3]string{{"", "", ""}, {"linux", "", "linux"}, {"", "chromium", "chromium"}, {"linux", "chromium", "linux/chromium"}} {
		if got := JoinVariant(tt[0], tt[1]); got != tt[2] {
			t.Errorf("JoinVariant(%q, %q) = %q", tt[0], tt[1], got)
		}
	}
}

func TestUploadOfSeveralBatches(t *testing.T) {
	s, ctx := open(t), context.Background()
	const tests = 2*sqliteBatch + 10
	var results []junit.Result
	owners := map[string]string{}
	// Every test ran in two variants, and only the second knows the file.
	for _, variant := range []string{"linux", "windows"} {
		for i := range tests {
			r := res(fmt.Sprint("t", i), junit.Failed, 2, 2, fmt.Sprint("error ", variant))
			r.Variant, r.DurationMS = variant, int64(i)
			if variant == "windows" {
				r.File = fmt.Sprint(i, ".go")
			}
			owners[r.Key] = fmt.Sprint("@team", i)
			results = append(results, r)
		}
	}
	for i := range 2 {
		u := run(i, fmt.Sprint("s", i))
		u.Owners = owners
		if got, err := s.Ingest(ctx, u, results); err != nil || got.Total != 2*tests {
			t.Fatalf("upload %d: %+v, %v", i, got, err)
		}
	}
	for table, want := range map[string]int{"tests": tests, "results": 4 * tests, "failures": 4 * tests, "failure_samples": 4 * tests} {
		if n := count(t, s, table); n != want {
			t.Errorf("%d rows in %s, want %d", n, table, want)
		}
	}
	scoreAll(t, s, t0.Add(24*time.Hour))
	rows, err := s.Statuses(ctx, Filter{}, t0)
	if err != nil || len(rows) != 2*tests {
		t.Fatalf("%d statuses, %v; want %d", len(rows), err, 2*tests)
	}
	for _, r := range rows {
		n := strings.TrimPrefix(r.Name, "t")
		if r.Key != "c::t"+n || r.File != n+".go" || r.Owner != "@team"+n || r.LastFailure != "error windows" {
			t.Fatalf("mixed up: %+v", r)
		}
	}
	var wrong int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM results r JOIN tests t ON t.id = r.test_id JOIN failures f
		ON f.run_id = r.run_id AND f.test_id = r.test_id AND f.variant = r.variant
		WHERE t.name <> 't' || r.duration_ms OR f.lost_ms <> r.duration_ms`).Scan(&wrong); err != nil || wrong > 0 {
		t.Errorf("%d results belong to another test, %v", wrong, err)
	}
}
