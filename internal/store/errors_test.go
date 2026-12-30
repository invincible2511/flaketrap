package store

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestSharedErrors(t *testing.T) {
	s, ctx := open(t), context.Background()
	const late = "timed out waiting for the queue"
	n := 0
	upload := func(suite, sha, variant string, results ...junit.Result) {
		t.Helper()
		n++
		u := run(n, sha)
		u.Suite, u.Variant = suite, variant
		if _, err := s.Ingest(ctx, u, results); err != nil {
			t.Fatal(err)
		}
	}
	// A pass after a retry on the same code proves that a test is flaky.
	flaky := func(key, msg string) junit.Result { return res(key, junit.Passed, 2, 1, msg) }
	ok := make([]junit.Result, 6) // enough of them that this is no outage
	for i := range ok {
		ok[i] = res("ok"+string(rune('0'+i)), junit.Passed, 1, 0, "")
	}
	for i := range 12 {
		sha := "s" + strconv.Itoa(i)
		upload("api", sha, "linux", append(ok, flaky("A", "dial tcp 10.0.0.1: connection refused"), flaky("B", "dial tcp 10.0.0.2: connection refused"))...)
		upload("web", sha, "", append(ok, flaky("C", "dial tcp 10.0.0.3: connection refused"), flaky("D", late), flaky("E", "want 3, got 4"), flaky("F", "want 5, got 6"))...)
		if i == 0 {
			// Two tests fail in the same way because of a change.
			upload("web", "bug", "", append(ok, res("ok0x", junit.Failed, 1, 1, late), res("ok1x", junit.Failed, 1, 1, late))...)
		}
	}
	// A test that is not flaky fails with the error of the others.
	upload("web", "bug", "", append(ok, res("H", junit.Failed, 1, 1, "dial tcp 10.0.0.9: connection refused"))...)
	now := t0.Add(48 * time.Hour)
	scoreAll(t, s, now)

	list := func(repo, suite string) []SharedError {
		t.Helper()
		out, err := s.SharedErrors(ctx, repo, suite, 10)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	all := list("", "")
	if len(all) != 1 || all[0].Tests != 3 || len(all[0].Examples) != 3 || all[0].Title != "dial tcp 10.0.0.3: connection refused" || all[0].Examples[0].Suite != "web" {
		t.Fatalf("shared errors = %+v, want the refused connection of three tests", all)
	}
	if got := list("", "api"); len(got) != 1 || got[0].Tests != 2 {
		t.Errorf("shared errors of api = %+v, want one of two tests", got)
	}
	if got := list("", "web"); len(got) != 0 {
		t.Errorf("shared errors of web = %+v, want none", got)
	}

	id := all[0].ID
	if !ValidErrorID(id) || ValidErrorID("x") || ValidErrorID("") {
		t.Errorf("%q is not a valid id, or others are", id)
	}
	tests, err := s.Statuses(ctx, Filter{Error: id, Sort: SortName}, now)
	if err != nil || len(tests) != 3 || tests[0].Name != "A" || tests[2].Name != "C" {
		t.Errorf("tests with the error = %+v, %v", tests, err)
	}
	counts, err := s.StateCounts(ctx, Filter{Error: id}, now)
	if err != nil || counts[score.Flaky] != 3 {
		t.Errorf("counts = %v, %v; want 3 tests", counts, err)
	}
	d, err := s.Test(ctx, tests[0].TestID, 10, now)
	if err != nil || d.Samples[0].ErrorID != id || d.Samples[0].OtherTests != 2 {
		t.Errorf("sample = %+v, %v; want the error that three tests share", d.Samples[0], err)
	}
	healthy, err := s.Statuses(ctx, Filter{Suite: "web", Search: "c::H", States: []score.State{score.New, score.Healthy}}, now)
	if err != nil || len(healthy) != 1 {
		t.Fatalf("H = %+v, %v", healthy, err)
	}
	if d, err := s.Test(ctx, healthy[0].TestID, 10, now); err != nil || d.Samples[0].OtherTests != 3 {
		t.Errorf("sample of H = %+v, %v; want 3 other tests", d.Samples[0], err)
	}
	if e, err := s.SharedError(ctx, id); err != nil || e.Tests != 3 || e.Title != all[0].Title {
		t.Errorf("SharedError = %+v, %v", e, err)
	}
	if _, err := s.SharedError(ctx, "0123456789abcdef"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown error gives %v, want ErrNotFound", err)
	}

	// Failures that an older version stored get their error later.
	if _, err := s.exec(ctx, `UPDATE failure_samples SET error_id = NULL`); err != nil {
		t.Fatal(err)
	}
	if got := list("", ""); len(got) != 0 {
		t.Errorf("shared errors before the update = %+v, want none", got)
	}
	if err := s.FindErrorIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := list("", ""); len(got) != 1 || got[0].ID != id || got[0].Tests != 3 {
		t.Errorf("shared errors after the update = %+v, want the same as before", got)
	}
	var left int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM failure_samples WHERE error_id IS NULL`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d failures have no error id, %v", left, err)
	}
}

// In an outage the error says nothing about the tests.
func TestAnOutageIsNoSharedError(t *testing.T) {
	s := open(t)
	if _, err := s.Ingest(context.Background(), run(1, "s"), []junit.Result{
		res("A", junit.Failed, 1, 1, "connection refused"), res("B", junit.Failed, 1, 1, "connection refused"), res("C", junit.Failed, 1, 1, "connection refused"),
		res("D", junit.Failed, 1, 1, "connection refused"), res("E", junit.Failed, 1, 1, "connection refused"), res("F", junit.Failed, 1, 1, "connection refused"),
		res("G", junit.Failed, 1, 1, "connection refused"), res("H", junit.Failed, 1, 1, "connection refused"), res("I", junit.Failed, 1, 1, "connection refused"),
		res("J", junit.Failed, 1, 1, "connection refused"),
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM failure_samples WHERE error_id = ''`).Scan(&n); err != nil || n != 10 {
		t.Errorf("%d of 10 failures have no error, %v", n, err)
	}
}
