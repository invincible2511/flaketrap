package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "ft.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func res(key string, out junit.Outcome, attempts, failed int, msg string) junit.Result {
	return junit.Result{Key: "c::" + key, Classname: "c", Name: key, Outcome: out,
		Attempts: attempts, FailedAttempts: failed, Message: msg}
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
	dir := t.TempDir()
	for range 2 {
		s, err := Open(context.Background(), filepath.Join(dir, "ft.db"))
		if err != nil {
			t.Fatal(err)
		}
		if n := count(t, s, "schema_migrations"); n != 1 {
			t.Fatalf("schema_migrations has %d rows", n)
		}
		s.Close()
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
	got, err := s.Statuses(ctx, Filter{Suite: "api", States: []score.State{score.Flaky, score.Broken}})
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
	again, _ := s.Statuses(ctx, Filter{States: []score.State{score.Flaky}})
	if len(again) != 1 || !again[0].Since.Equal(states["flaky"].Since) {
		t.Errorf("since changed: %+v", again)
	}
	none, _ := s.Statuses(ctx, Filter{Suite: "other"})
	if len(none) != 0 {
		t.Errorf("suite filter leaked %d rows", len(none))
	}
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
