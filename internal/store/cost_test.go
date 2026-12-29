package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// costUpload is one upload. Times are hours after t0.
type costUpload struct {
	at      float64
	suite   string
	ci      string
	attempt int
	variant string
	sha     string
	took    time.Duration
	void    bool
	results []junit.Result
}

// scoreAll is what the server does with new uploads, or with everything when
// ids is empty.
func scoreAll(t *testing.T, s *Store, now time.Time, ids ...int64) {
	t.Helper()
	ctx, cfg, main := context.Background(), score.DefaultConfig(), ProtectedBranches([]string{"main"})
	var err error
	if len(ids) == 0 {
		_, err = s.Rescore(ctx, now, cfg, main)
	} else {
		_, err = s.RescoreRuns(ctx, ids, now, cfg, main)
	}
	if err == nil {
		err = s.UpdateCosts(ctx, now, cfg.Window, ids)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func timed(r junit.Result, ms int64) junit.Result {
	r.DurationMS = ms
	return r
}

func TestCosts(t *testing.T) {
	const race = "race"
	pass := func(key string) junit.Result { return timed(res(key, junit.Passed, 1, 0, ""), 1000) }
	fail := func(key, msg string) junit.Result { return timed(res(key, junit.Failed, 1, 1, msg), 4000) }
	// history makes c::a and c::w known for their race and adds one build
	// each that is not broken.
	history := []costUpload{
		{at: 0, ci: "h1", attempt: 1, sha: "h1", results: []junit.Result{timed(res("a", junit.Passed, 2, 1, race), 0), timed(res("a/x", junit.Passed, 2, 1, race), 0)}},
		{at: 0, suite: "web", ci: "h2", attempt: 1, sha: "h2", results: []junit.Result{timed(res("w", junit.Passed, 2, 1, race), 0)}},
	}
	type want struct {
		tests map[string]Cost
		// Builds and costs of the repository and of its suite api.
		all, api CostSummary
	}
	for _, c := range []struct {
		name    string
		uploads []costUpload
		want    want
	}{
		{"run again", []costUpload{
			{at: 1, ci: "1", attempt: 1, took: time.Minute, results: []junit.Result{fail("a", race), pass("b")}},
			{at: 2, ci: "1", attempt: 2, took: 10 * time.Minute, results: []junit.Result{pass("a"), pass("b")}},
		}, want{map[string]Cost{"c::a": {1, 604_000, false}}, CostSummary{4, Cost{1, 604_000, false}}, CostSummary{3, Cost{1, 604_000, false}}}},
		{"run again, not measured, still failing", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race), pass("b")}},
			{at: 2, ci: "1", attempt: 2, results: []junit.Result{fail("a", race), pass("b")}},
		}, want{map[string]Cost{"c::a": {2, 9000, true}}, CostSummary{4, Cost{2, 9000, true}}, CostSummary{3, Cost{2, 9000, true}}}},
		{"the change is to blame", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race), fail("b", "a bug")}},
			{at: 2, ci: "2", attempt: 1, results: []junit.Result{fail("a", "a bug")}},
		}, want{map[string]Cost{"c::a": {0, 4000, false}}, CostSummary{4, Cost{0, 4000, false}}, CostSummary{3, Cost{0, 4000, false}}}},
		{"passed on retry", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{timed(res("a", junit.Passed, 3, 2, race), 3000)}},
		}, want{map[string]Cost{"c::a": {0, 2000, false}}, CostSummary{3, Cost{0, 2000, false}}, CostSummary{2, Cost{0, 2000, false}}}},
		{"one build, two suites", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 1, suite: "web", ci: "1", attempt: 1, results: []junit.Result{fail("w", race)}},
		}, want{map[string]Cost{"c::a": {1, 4000, false}, "c::w": {1, 4000, false}}, CostSummary{3, Cost{1, 8000, false}}, CostSummary{2, Cost{1, 4000, false}}}},
		{"one build, the other suite found a bug", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 1, suite: "web", ci: "1", attempt: 1, results: []junit.Result{fail("w", "a bug")}},
		}, want{map[string]Cost{"c::a": {0, 4000, false}}, CostSummary{3, Cost{0, 4000, false}}, CostSummary{2, Cost{0, 4000, false}}}},
		{"cancelled", []costUpload{
			{at: 1, ci: "1", attempt: 1, void: true, results: []junit.Result{fail("a", race)}},
			{at: 2, ci: "1", attempt: 2, took: time.Hour, results: []junit.Result{pass("a")}},
		}, want{nil, CostSummary{3, Cost{}}, CostSummary{2, Cost{}}}},
		{"the job tried again by itself", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 2, ci: "1", attempt: 1, took: time.Hour, results: []junit.Result{pass("a")}},
		}, want{map[string]Cost{"c::a": {0, 4000, false}}, CostSummary{3, Cost{0, 4000, false}}, CostSummary{2, Cost{0, 4000, false}}}},
		{"shards and variants do not repeat each other", []costUpload{
			{at: 1, ci: "1", attempt: 1, variant: "linux", results: []junit.Result{fail("a", race)}},
			{at: 2, ci: "1", attempt: 2, variant: "windows", took: time.Hour, results: []junit.Result{pass("a")}},
			{at: 2, ci: "1", attempt: 2, variant: "linux", took: time.Hour, results: []junit.Result{pass("b")}},
		}, want{map[string]Cost{"c::a": {1, 4000, false}}, CostSummary{4, Cost{1, 4000, false}}, CostSummary{3, Cost{1, 4000, false}}}},
		{"another job is still red", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 1, suite: "web", ci: "1", attempt: 1, results: []junit.Result{fail("w", "a bug")}},
			{at: 2, ci: "1", attempt: 2, took: time.Hour, results: []junit.Result{fail("a", race)}},
			{at: 3, ci: "1", attempt: 3, took: time.Hour, results: []junit.Result{pass("a")}},
		}, want{map[string]Cost{"c::a": {0, 8000, false}}, CostSummary{5, Cost{0, 8000, false}}, CostSummary{4, Cost{0, 8000, false}}}},
		{"another job was cancelled and did not run again", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 1, suite: "web", ci: "1", attempt: 1, void: true, results: []junit.Result{pass("w")}},
			{at: 2, ci: "1", attempt: 2, results: []junit.Result{fail("a", race)}},
		}, want{map[string]Cost{"c::a": {0, 8000, false}}, CostSummary{2, Cost{0, 8000, false}}, CostSummary{1, Cost{0, 8000, false}}}},
		{"a cancelled job that ran again", []costUpload{
			{at: 1, ci: "1", attempt: 1, void: true, results: []junit.Result{pass("a")}},
			{at: 2, ci: "1", attempt: 2, results: []junit.Result{fail("a", race)}},
		}, want{map[string]Cost{"c::a": {1, 4000, false}}, CostSummary{3, Cost{1, 4000, false}}, CostSummary{2, Cost{1, 4000, false}}}},
		{"cancelled after it was counted", []costUpload{
			{at: 30, ci: "1", attempt: 1, results: []junit.Result{timed(res("a", junit.Failed, 1, 1, race), 0)}},
			{at: 30, suite: "web", ci: "1", attempt: 1, void: true, results: []junit.Result{pass("w")}},
		}, want{nil, CostSummary{2, Cost{}}, CostSummary{1, Cost{}}}},
		{"an earlier part moves the build to the day before", []costUpload{
			{at: 39.1, ci: "1", attempt: 1, results: []junit.Result{timed(res("a", junit.Failed, 1, 1, race), 0)}},
			{at: 38.9, ci: "1", attempt: 1, results: []junit.Result{pass("b")}},
		}, want{map[string]Cost{"c::a": {1, 0, false}}, CostSummary{3, Cost{1, 0, false}}, CostSummary{2, Cost{1, 0, false}}}},
		{"run again days later", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race)}},
			{at: 49, ci: "1", attempt: 2, took: 10 * time.Minute, results: []junit.Result{pass("a")}},
		}, want{map[string]Cost{"c::a": {1, 604_000, false}}, CostSummary{4, Cost{1, 604_000, false}}, CostSummary{3, Cost{1, 604_000, false}}}},
		{"subtests", []costUpload{
			{at: 1, ci: "1", attempt: 1, results: []junit.Result{fail("a", race), fail("a/x", race)}},
			{at: 2, ci: "1", attempt: 2, results: []junit.Result{pass("a"), pass("a/x"), pass("a/y")}},
		}, want{map[string]Cost{"c::a": {1, 1000, true}, "c::a/x": {1, 5000, true}}, CostSummary{4, Cost{1, 6000, true}}, CostSummary{3, Cost{1, 6000, true}}}},
		{"no CI, one commit", []costUpload{
			{at: 1, sha: "x", results: []junit.Result{fail("a", race)}},
			{at: 1, suite: "web", sha: "x", results: []junit.Result{fail("w", "a bug")}},
		}, want{map[string]Cost{"c::a": {0, 4000, false}}, CostSummary{3, Cost{0, 4000, false}}, CostSummary{2, Cost{0, 4000, false}}}},
		{"no CI", []costUpload{
			{at: 1, results: []junit.Result{fail("a", race)}},
			{at: 2, results: []junit.Result{fail("a", race)}},
		}, want{map[string]Cost{"c::a": {2, 8000, false}}, CostSummary{4, Cost{2, 8000, false}}, CostSummary{3, Cost{2, 8000, false}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, ctx := open(t), context.Background()
			now := t0.Add(72 * time.Hour)
			upload := func(u costUpload, i int) int64 {
				t.Helper()
				r := Run{Repo: "o/r", Suite: u.suite, SHA: u.sha, Branch: "pr", PR: 7, CIRunID: u.ci, CIAttempt: u.attempt, Variant: u.variant,
					StartedAt: t0.Add(time.Duration(u.at * float64(time.Hour))), Duration: u.took, Cancelled: u.void, IdemKey: fmt.Sprint(i)}
				if r.Suite == "" {
					r.Suite = "api"
				}
				if r.SHA == "" {
					// Another commit each time: only the known error tells.
					r.SHA = "sha" + r.IdemKey
				}
				got, err := s.Ingest(ctx, r, u.results)
				if err != nil {
					t.Fatal(err)
				}
				return got.RunID
			}
			check := func(when string) {
				t.Helper()
				rows, err := s.Statuses(ctx, Filter{}, now)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]Cost{}
				for _, r := range rows {
					if *r.Cost != (Cost{}) {
						got[r.Key] = *r.Cost
					}
				}
				if !maps.Equal(got, c.want.tests) {
					t.Errorf("%s: tests cost %+v, want %+v", when, got, c.want.tests)
				}
				for suite, want := range map[string]CostSummary{"": c.want.all, "api": c.want.api} {
					if got, err := s.Costs(ctx, "o/r", suite, t0); err != nil || got != want {
						t.Errorf("%s: suite %q cost %+v, %v, want %+v", when, suite, got, err, want)
					}
				}
			}
			n := 0
			for _, u := range history {
				n++
				upload(u, n)
			}
			scoreAll(t, s, now)
			for _, u := range c.uploads {
				n++
				id := upload(u, n)
				scoreAll(t, s, now, id)
			}
			check("one by one")
			scoreAll(t, s, now)
			check("all at once")

			// The days stay when the window moves on.
			c.want.tests = nil
			now = now.Add(30 * 24 * time.Hour)
			scoreAll(t, s, now)
			check("later")
		})
	}
}

func TestCostOfMutedAndBroken(t *testing.T) {
	s, ctx := open(t), context.Background()
	n := 0
	upload := func(branch string, results ...junit.Result) {
		t.Helper()
		n++
		r := run(n, fmt.Sprint("s", n))
		r.Branch = branch
		if branch != "main" {
			r.PR = 7
		}
		if _, err := s.Ingest(ctx, r, results); err != nil {
			t.Fatal(err)
		}
	}
	costs := func(key string) Cost {
		t.Helper()
		now := t0.Add(48 * time.Hour)
		scoreAll(t, s, now)
		rows, err := s.Statuses(ctx, Filter{}, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Key == key {
				return *r.Cost
			}
		}
		t.Fatalf("no status of %s", key)
		return Cost{}
	}

	upload("pr", res("a", junit.Passed, 2, 1, "race"))
	upload("pr", res("a", junit.Failed, 1, 1, "race"))
	if c := costs("c::a"); c.BuildsBroken != 1 {
		t.Errorf("before quarantine: %+v", c)
	}
	ref := TestRef{Suite: "api", Key: "c::a"}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	upload("pr", res("a", junit.Failed, 1, 1, "race"))
	// What happened under quarantine must not change when it ends.
	if err := s.Unquarantine(ctx, ref, "me", t0); err != nil {
		t.Fatal(err)
	}
	if c := costs("c::a"); c.BuildsBroken != 1 {
		t.Errorf("muted failure: %+v", c)
	}
	upload("pr", res("a", junit.Failed, 1, 1, "race"))
	if c := costs("c::a"); c.BuildsBroken != 2 {
		t.Errorf("after quarantine: %+v", c)
	}

	// The pull request fails before the bug is on main, and the first run on
	// main has the bug too. Only what fails after it is not to blame.
	upload("pr", res("b", junit.Failed, 1, 1, "a bug"))
	for range 3 {
		upload("main", res("b", junit.Passed, 1, 0, ""))
	}
	for range 3 {
		upload("main", res("b", junit.Failed, 1, 1, "a bug"))
	}
	upload("other pr", res("b", junit.Failed, 1, 1, "a bug"))
	if c := costs("c::b"); c.BuildsBroken != 3 {
		t.Errorf("broken test: %+v, want 3 builds", c)
	}
}

func TestCostDaysOutliveRuns(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i := range 2 {
		if _, err := s.Ingest(ctx, run(i, fmt.Sprint("s", i)), []junit.Result{res("a", junit.Passed, 2, 1, "race")}); err != nil {
			t.Fatal(err)
		}
	}
	builds := func() int {
		t.Helper()
		scoreAll(t, s, t0.Add(5*time.Hour))
		c, err := s.Costs(ctx, "", "", t0)
		if err != nil {
			t.Fatal(err)
		}
		return c.Builds
	}
	if n := builds(); n != 2 {
		t.Fatalf("%d builds, want 2", n)
	}
	if _, err := s.Retain(ctx, t0.Add(30*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "runs"); n != 1 {
		t.Fatalf("%d runs left, want 1", n)
	}
	if n := builds(); n != 2 {
		t.Errorf("%d builds after a run was deleted, want 2", n)
	}
}

// uploadOne stores one result as a build of its own, hours after t0.
func uploadOne(t *testing.T, s *Store, hour int, sha string, attempt int, r junit.Result) {
	t.Helper()
	u := run(hour, sha)
	u.CIRunID, u.CIAttempt = sha, attempt
	if _, err := s.Ingest(context.Background(), u, []junit.Result{r}); err != nil {
		t.Fatal(err)
	}
}

func costOf(t *testing.T, s *Store, key string) Cost {
	t.Helper()
	rows, err := s.Statuses(context.Background(), Filter{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Key == key {
			return *r.Cost
		}
	}
	t.Fatalf("no status of %s", key)
	return Cost{}
}

func TestCommitThatBrokeTheTest(t *testing.T) {
	s := open(t)
	bug := res("b", junit.Failed, 1, 1, "a bug")
	for i := range 3 {
		uploadOne(t, s, i, fmt.Sprint("ok", i), 1, res("b", junit.Passed, 1, 0, ""))
	}
	for i := range 3 {
		uploadOne(t, s, 3+i, "bad", 1+i, bug)
	}
	scoreAll(t, s, t0.Add(24*time.Hour))
	if c := costOf(t, s, "c::b"); c.BuildsBroken != 0 {
		t.Errorf("the commit that broke the test ran again: %+v", c)
	}
	uploadOne(t, s, 6, "next", 1, bug)
	scoreAll(t, s, t0.Add(24*time.Hour))
	if c := costOf(t, s, "c::b"); c.BuildsBroken != 1 {
		t.Errorf("the next commit: %+v, want 1 build", c)
	}
	// It was fixed before that run, but the result arrives late.
	late := run(5, "fix")
	late.StartedAt, late.IdemKey = t0.Add(5*time.Hour+30*time.Minute), "late"
	if _, err := s.Ingest(context.Background(), late, []junit.Result{res("b", junit.Passed, 1, 0, "")}); err != nil {
		t.Fatal(err)
	}
	scoreAll(t, s, t0.Add(24*time.Hour))
	if c := costOf(t, s, "c::b"); c.BuildsBroken != 0 {
		t.Errorf("after a late pass: %+v", c)
	}
}

func TestQuarantineDoesNotExcuseThePast(t *testing.T) {
	s, ctx := open(t), context.Background()
	bug := res("b", junit.Failed, 1, 1, "a bug")
	uploadOne(t, s, 0, "x", 1, bug)
	scoreAll(t, s, t0.Add(24*time.Hour))
	ref := TestRef{Suite: "api", Key: "c::b"}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Unquarantine(ctx, ref, "me", t0); err != nil {
		t.Fatal(err)
	}
	scoreAll(t, s, t0.Add(24*time.Hour))
	if c := costOf(t, s, "c::b"); c != (Cost{}) {
		t.Errorf("before the quarantine: %+v", c)
	}
	time.Sleep(5 * time.Millisecond)
	uploadOne(t, s, 1, "y", 1, bug)
	scoreAll(t, s, t0.Add(24*time.Hour))
	if c := costOf(t, s, "c::b"); c.BuildsBroken != 1 {
		t.Errorf("after the quarantine: %+v, want 1 build", c)
	}
}

func TestUpgradeMutesQuarantinedFailures(t *testing.T) {
	s, ctx := open(t), context.Background()
	fail := func(hour int, key string) {
		uploadOne(t, s, hour, fmt.Sprint(hour), 1, res(key, junit.Failed, 1, 1, "race"))
	}
	fail(0, "a")
	fail(1, "b")
	time.Sleep(5 * time.Millisecond)
	ref := TestRef{Suite: "api", Key: "c::a"}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Actor: "me"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	fail(2, "a")
	fail(3, "b")
	if err := s.Unquarantine(ctx, ref, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE results SET muted = ?`, false); err != nil {
		t.Fatal(err)
	}
	file := "migrations/0010_cost.sql"
	if s.db.postgres {
		file = "migrations/postgres/0006_cost.sql"
	}
	sql, err := fs.ReadFile(migrations, file)
	if err != nil {
		t.Fatal(err)
	}
	_, update, _ := strings.Cut(string(sql), "UPDATE results")
	update, _, _ = strings.Cut(update, ";")
	if _, err := s.db.Exec("UPDATE results" + update); err != nil {
		t.Fatal(err)
	}
	var runs string
	if err := s.db.QueryRow(`SELECT COALESCE(MIN(run_id), 0) || '-' || COUNT(*) FROM results WHERE muted = ?`, true).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != "3-1" {
		t.Errorf("first muted run and their number: %s, want 3-1", runs)
	}
}

// Without the index of failures these queries read every result of two weeks.
func TestFailuresAreReadFromTheirIndex(t *testing.T) {
	s := open(t)
	if s.db.postgres {
		t.Skip("PostgreSQL chooses by the size of the table")
	}
	for _, from := range []string{
		`results WHERE failed_attempts > 0 AND cause <> 'flaky' AND +run_id >= 1`,
		`results r JOIN tests t ON t.id = r.test_id WHERE r.failed_attempts > 0 AND +r.run_id >= 1`,
	} {
		rows, err := s.db.QueryContext(context.Background(), `EXPLAIN QUERY PLAN SELECT failure_fp FROM `+from)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var a, b, c int
			var line string
			if err := rows.Scan(&a, &b, &c, &line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil || !strings.Contains(plan.String(), "results_failed") {
			t.Errorf("%s, %v:\n%s", from, err, plan.String())
		}
	}
}

func TestLost(t *testing.T) {
	for want, c := range map[string]Cost{
		"": {}, "<1s": {LostMS: 5}, "59s": {LostMS: 59_900}, "~12m": {LostMS: 12*60_000 + 30_000, LostEstimated: true},
		"3h 5m": {LostMS: (3*60 + 5) * 60_000}, "50h 0m": {LostMS: 50 * 3_600_000},
	} {
		if got := c.Lost(); got != want {
			t.Errorf("%+v: %q, want %q", c, got, want)
		}
	}
}
