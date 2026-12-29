package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func setState(t *testing.T, s *Store, key, variant string, st score.State) {
	t.Helper()
	id, err := s.FindTest(context.Background(), TestRef{Suite: "api", Key: "c::" + key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO test_status (test_id, variant, state, score, rank, runs, red_runs, commits,
		mixed_commits, flips, since, updated_at) VALUES (?, ?, ?, 0, 0, 0, 0, 0, 0, 0, 0, 0)
		ON CONFLICT (test_id, variant) DO UPDATE SET state = excluded.state`, id, variant, string(st)); err != nil {
		t.Fatal(err)
	}
}

func TestTokens(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, _, err := s.CreateToken(ctx, "ci", ScopeIngest, "", t0); err == nil {
		t.Fatal("ingest token without repo accepted")
	}
	if _, _, err := s.CreateToken(ctx, "x", "root", "", t0); err == nil {
		t.Fatal("unknown scope accepted")
	}
	secret, tok, err := s.CreateToken(ctx, "ci", ScopeIngest, "o/r", t0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "ft_") || len(secret) != 67 {
		t.Fatalf("secret = %q", secret)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT hash FROM tokens WHERE id = ?`, tok.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, secret[3:]) {
		t.Fatal("secret stored in clear")
	}
	got, err := s.VerifyToken(ctx, secret, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != tok.ID || got.Scope != ScopeIngest || got.Repo != "o/r" || got.LastUsedAt.IsZero() {
		t.Fatalf("verify = %+v", got)
	}
	for _, bad := range []string{"", "ft_", secret + "x", strings.TrimPrefix(secret, "ft_")} {
		if _, err := s.VerifyToken(ctx, bad, t0); !errors.Is(err, ErrNotFound) {
			t.Fatalf("VerifyToken(%q) err = %v", bad, err)
		}
	}
	if err := s.RevokeToken(ctx, tok.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyToken(ctx, secret, t0.Add(3*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked token verified: %v", err)
	}
	if err := s.RevokeToken(ctx, 999, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke missing err = %v", err)
	}
	list, err := s.Tokens(ctx)
	if err != nil || len(list) != 1 || list[0].RevokedAt.IsZero() {
		t.Fatalf("tokens = %+v, %v", list, err)
	}
}

func TestQuarantineLifecycle(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{
		res("a", junit.Failed, 1, 1, "boom"), res("b", junit.Passed, 1, 0, ""), res("c", junit.Failed, 1, 1, "x"),
	}); err != nil {
		t.Fatal(err)
	}
	ref := func(k string) TestRef { return TestRef{Suite: "api", Key: "c::" + k} }
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref("missing")}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing test err = %v", err)
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref("a"), Mode: "delete"}, t0); err == nil {
		t.Fatal("bad mode accepted")
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref("a"), Reason: "flaky lock", Owner: "@db", Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref("b"), ExpiresAt: t0.Add(time.Hour), Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref("c"), Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	setState(t, s, "c", "", score.Broken)

	list, err := s.QuarantineList(ctx, QuarantineFilter{Suite: "api"}, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Key != "c::a" || list[1].Key != "c::c" {
		t.Fatalf("expired entry listed or order wrong: %+v", list)
	}
	if list[0].Mode != ModeMuteKnown || len(list[0].KnownFailures) != 1 || list[0].Source != SourceManual || list[0].Reason != "flaky lock" || !list[0].Muted() {
		t.Fatalf("entry a = %+v", list[0])
	}
	if list[1].State != score.Broken || list[1].Muted() {
		t.Fatalf("BROKEN test still muted: %+v", list[1])
	}
	all, _ := s.QuarantineList(ctx, QuarantineFilter{Expired: true}, t0.Add(2*time.Hour))
	if len(all) != 3 {
		t.Fatalf("with expired: %d entries", len(all))
	}

	sum, err := s.RunSummary(ctx, 1, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Tests) != 2 || !sum.Tests[0].Muted() || sum.Tests[1].Muted() || sum.Tests[0].Message != "boom" {
		t.Fatalf("summary = %+v", sum.Tests)
	}

	if err := s.Unquarantine(ctx, ref("a"), "me", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Unquarantine(ctx, ref("a"), "me", t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unquarantine err = %v", err)
	}
	if n := count(t, s, "audit_events"); n != 4 {
		t.Fatalf("audit events = %d, want 4", n)
	}
}

func TestFindTestNeedsRepoWhenAmbiguous(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i, repo := range []string{"o/one", "o/two"} {
		r := run(i, "s")
		r.Repo = repo
		if _, err := s.Ingest(ctx, r, []junit.Result{res("a", junit.Passed, 1, 0, "")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.FindTest(ctx, TestRef{Suite: "api", Key: "c::a"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("ambiguous err = %v", err)
	}
	if _, err := s.FindTest(ctx, TestRef{Repo: "o/two", Suite: "api", Key: "c::a"}); err != nil {
		t.Fatal(err)
	}
}

func TestAutoQuarantineCap(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	var rs []junit.Result
	for i := range 100 {
		rs = append(rs, res(fmt.Sprintf("t%03d", i), junit.Passed, 1, 0, ""))
	}
	if _, err := s.Ingest(ctx, run(1, "s1"), rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		setState(t, s, r.Name, "", score.Healthy)
	}
	setState(t, s, "t001", "", score.Flaky)
	setState(t, s, "t002", "linux", score.Flaky)
	setState(t, s, "t003", "", score.Flaky)
	setState(t, s, "t003", "linux", score.Broken)

	cfg := DefaultAutoQuarantine()
	got, err := s.AutoQuarantine(ctx, cfg, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Added != 2 || len(got.OverLimit) != 0 {
		t.Fatalf("first pass = %+v, want 2 added (BROKEN t003 skipped)", got)
	}
	list, _ := s.QuarantineList(ctx, QuarantineFilter{}, t0)
	if len(list) != 2 || list[0].Source != SourceAuto || !list[0].ExpiresAt.Equal(t0.Add(cfg.For)) {
		t.Fatalf("auto entries = %+v", list)
	}

	setState(t, s, "t004", "", score.Flaky)
	got, err = s.AutoQuarantine(ctx, cfg, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Added != 0 || len(got.OverLimit) != 1 || got.OverLimit[0] != (SuiteRef{"o/r", "api"}) {
		t.Fatalf("over cap = %+v, want suite reported and nothing added", got)
	}
}

func TestRescoreRunsTouchesOnlyThatRun(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	protected := ProtectedBranches([]string{"main"})
	if _, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{res("a", junit.Passed, 1, 0, "")}); err != nil {
		t.Fatal(err)
	}
	second, err := s.Ingest(ctx, run(2, "s2"), []junit.Result{res("b", junit.Passed, 1, 0, "")})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.RescoreRuns(ctx, []int64{second.RunID}, t0.Add(3*time.Hour), score.DefaultConfig(), protected)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rescored %d statuses, want 1", n)
	}
	rows, _ := s.Statuses(ctx, Filter{}, t0)
	if len(rows) != 1 || rows[0].Key != "c::b" || rows[0].TestID == 0 {
		t.Fatalf("statuses = %+v", rows)
	}
	if n, _ := s.RescoreRuns(ctx, nil, t0, score.DefaultConfig(), protected); n != 0 {
		t.Fatalf("empty run list rescored %d", n)
	}
}

// The run can come from a machine whose clock is ahead.
func TestRescoreRunsCountsARunFromAFastClock(t *testing.T) {
	s, ctx := open(t), context.Background()
	got, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{res("a", junit.Failed, 1, 1, "x")})
	if err != nil {
		t.Fatal(err)
	}
	now := run(1, "s1").StartedAt.Add(-2 * time.Second)
	if _, err := s.RescoreRuns(ctx, []int64{got.RunID}, now, score.DefaultConfig(), ProtectedBranches(nil)); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.Statuses(ctx, Filter{}, t0); err != nil || len(rows) != 1 || rows[0].Runs != 1 {
		t.Errorf("statuses = %+v, %v; want the run counted", rows, err)
	}
}

// A pass over new runs may skip tests, but never one whose state changes.
func TestRescoreRunsAgreesWithRescore(t *testing.T) {
	ctx, cfg, protected := context.Background(), score.DefaultConfig(), ProtectedBranches([]string{"main"})
	rnd := rand.New(rand.NewPCG(1, 2))
	s := open(t)
	states := func() map[string]score.State {
		rows, err := s.Statuses(ctx, Filter{}, t0)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]score.State{}
		for _, r := range rows {
			got[r.Key+"/"+r.Variant] = r.State
		}
		return got
	}
	seen := map[score.State]bool{}
	for i := range 60 {
		var results []junit.Result
		for name, share := range map[string]float64{"good": 0, "flaky": 0.4, "rare": 0.05, "broken": 1, "late": 0, "fixed": 1} {
			if name == "late" && i < 30 {
				continue
			}
			out, failed := junit.Passed, 0
			if rnd.Float64() < share && (name != "fixed" || i < 10) {
				out, failed = junit.Failed, 1
			}
			r := res(name, out, 1, failed, "")
			r.Variant = []string{"", "linux"}[i%2]
			results = append(results, r)
		}
		got, err := s.Ingest(ctx, run(i, fmt.Sprintf("s%d", i/3)), results)
		if err != nil {
			t.Fatal(err)
		}
		now := t0.Add(time.Duration(i) * time.Hour)
		if _, err := s.RescoreRuns(ctx, []int64{got.RunID}, now, cfg, protected); err != nil {
			t.Fatal(err)
		}
		quick := states()
		if _, err := s.Rescore(ctx, now, cfg, protected); err != nil {
			t.Fatal(err)
		}
		if full := states(); !maps.Equal(quick, full) {
			t.Fatalf("after run %d: %v, the full rescore says %v", i, quick, full)
		}
		for _, st := range quick {
			seen[st] = true
		}
	}
	for _, st := range []score.State{score.New, score.Healthy, score.Flaky, score.Broken} {
		if !seen[st] {
			t.Errorf("no test was ever %s, so that state is not covered", st)
		}
	}
}

func TestTestDetailAndRuns(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i := range 3 {
		out, failed := junit.Passed, 0
		if i == 1 {
			out, failed = junit.Failed, 1
		}
		if _, err := s.Ingest(ctx, run(i, fmt.Sprintf("s%d", i)), []junit.Result{res("a", out, 1, failed, "kaput")}); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := s.Runs(ctx, RunFilter{Suite: "api", Limit: 2})
	if err != nil || len(runs) != 2 || runs[0].SHA != "s2" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if _, err := s.RunSummary(ctx, 99, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run err = %v", err)
	}
	id, _ := s.FindTest(ctx, TestRef{Suite: "api", Key: "c::a"})
	d, err := s.Test(ctx, id, 10, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.History) != 3 || d.History[0].SHA != "s2" || len(d.Samples) != 1 || d.Samples[0].Message != "kaput" || d.Quarantine != nil {
		t.Fatalf("detail = %+v", d)
	}
	if _, err := s.Test(ctx, 999, 10, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing test err = %v", err)
	}
}

func TestSessions(t *testing.T) {
	s, ctx := open(t), context.Background()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	secret, tok, err := s.CreateToken(ctx, "ro", ScopeRead, "", at)
	if err != nil {
		t.Fatal(err)
	}
	_, other, _ := s.CreateToken(ctx, "ro2", ScopeAdmin, "", at)
	var sessions []string
	for _, id := range []int64{tok.ID, tok.ID, other.ID} {
		sec, err := s.CreateSession(ctx, id, at, at.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, sec)
	}
	live := func(at time.Time) string {
		out := ""
		for _, sec := range sessions {
			got, err := s.VerifySession(ctx, sec, at)
			switch {
			case err == nil:
				out += got.Name + " "
			case errors.Is(err, ErrNotFound):
				out += "- "
			default:
				t.Fatal(err)
			}
		}
		return out
	}
	if got := live(at); got != "ro ro ro2 " {
		t.Fatalf("live = %q", got)
	}
	if got := live(at.Add(time.Hour)); got != "- - - " {
		t.Fatalf("after expiry = %q", got)
	}
	if _, err := s.VerifyToken(ctx, sessions[0], at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session accepted as a token: %v", err)
	}
	if _, err := s.VerifySession(ctx, secret, at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token accepted as a session: %v", err)
	}
	if err := s.EndSession(ctx, sessions[0]); err != nil {
		t.Fatal(err)
	}
	if got := live(at); got != "- ro ro2 " {
		t.Fatalf("after sign-out = %q", got)
	}
	if n, err := s.EndSessions(ctx, tok.ID); err != nil || n != 1 {
		t.Fatalf("EndSessions = %d, %v", n, err)
	}
	if got := live(at); got != "- - ro2 " {
		t.Fatalf("after signing the token out = %q", got)
	}
	if _, err := s.EndSessions(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
	if err := s.PruneSessions(ctx, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "sessions"); n != 0 {
		t.Fatalf("%d sessions after pruning", n)
	}
}

func TestWritersQueue(t *testing.T) {
	s, ctx := open(t), context.Background()
	if s.db.postgres {
		t.Skip("PostgreSQL has many writers")
	}
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	secret, tok, err := s.CreateToken(ctx, "ro", ScopeRead, "", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.lockWriter(ctx); err != nil { // a long write is running
		t.Fatal(err)
	}
	if _, err := s.VerifyToken(ctx, secret, at); err != nil {
		t.Errorf("reading a token waits for the writer: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := s.CreateSession(short, tok.ID, at, at.Add(time.Hour)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a write ignores its deadline: %v", err)
	}
	done := make(chan error)
	go func() { _, err := s.CreateSession(ctx, tok.ID, at, at.Add(time.Hour)); done <- err }()
	time.Sleep(50 * time.Millisecond)
	s.unlockWriter()
	if err := <-done; err != nil {
		t.Errorf("the queued write failed: %v", err)
	}
}

func TestSummaryLimitsMessages(t *testing.T) {
	s, ctx := open(t), context.Background()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var results []junit.Result
	for i := range summaryMessages + 20 {
		name := fmt.Sprintf("T%04d", i)
		results = append(results, junit.Result{Key: "p::" + name, Classname: "p", Name: name, Outcome: junit.Failed, Attempts: 1, FailedAttempts: 1, Message: "boom"})
	}
	res, err := s.Ingest(ctx, Run{Suite: "api", IdemKey: "k", StartedAt: at}, results)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := s.RunSummary(ctx, res.RunID, at)
	if err != nil || len(sum.Tests) != summaryMessages+20 {
		t.Fatalf("%d tests, %v", len(sum.Tests), err)
	}
	for i, tt := range sum.Tests {
		if (tt.Message != "") != (i < summaryMessages) {
			t.Fatalf("test %d has message %q", i, tt.Message)
		}
	}
}
