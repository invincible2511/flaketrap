package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestMuteKnownMutesOnlyKnownErrors(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := time.Now().UTC().Add(-time.Hour)
	n := 0
	ingest := func(sha string, pr int, out junit.Outcome, msg string) RunTest {
		t.Helper()
		// An error is known only to runs stored after the millisecond in
		// which it was learned.
		time.Sleep(2 * time.Millisecond)
		n++
		r := Run{Repo: "o/r", Suite: "api", SHA: sha, Branch: "b", PR: pr, StartedAt: now, IdemKey: fmt.Sprint(n)}
		failed := 0
		if out == junit.Failed {
			failed = 1
		}
		got, err := s.Ingest(ctx, r, []junit.Result{res("a", out, 1, failed, msg)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RescoreRuns(ctx, []int64{got.RunID}, time.Now(), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
			t.Fatal(err)
		}
		sum, err := s.RunSummary(ctx, got.RunID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(sum.Tests) == 0 {
			return RunTest{}
		}
		return sum.Tests[0]
	}
	quarantine := func(owner string) {
		t.Helper()
		req := QuarantineRequest{TestRef: TestRef{Suite: "api", Key: "c::a"}, Owner: owner, Actor: "me"}
		if err := s.Quarantine(ctx, req, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	ingest("s1", 0, junit.Failed, "timeout after 3s")
	quarantine("@one")
	if got := ingest("s2", 1, junit.Failed, "timeout after 70ms"); !got.Known || !got.Muted() {
		t.Errorf("error on record when quarantined: %+v", got)
	}
	if got := ingest("s3", 2, junit.Failed, "nil pointer"); got.Known || got.Muted() || !got.NewError() {
		t.Errorf("new error: %+v", got)
	}
	quarantine("@two")
	if got := ingest("s4", 2, junit.Failed, "nil pointer"); !got.NewError() {
		t.Errorf("a new owner accepted the new error: %+v", got)
	}

	// The next push fixes the bug, which proves nothing about the error.
	ingest("s5", 2, junit.Passed, "")
	if got := ingest("s6", 3, junit.Failed, "nil pointer"); !got.NewError() {
		t.Errorf("a fix made the error known: %+v", got)
	}

	first := ingest("s7", 4, junit.Failed, "connection reset")
	firstRun := int64(n)
	ingest("s7", 4, junit.Passed, "")
	if got := ingest("s8", 5, junit.Failed, "connection reset"); !first.NewError() || !got.Muted() {
		t.Errorf("error that passed on the same commit: first %+v, then %+v", first, got)
	}
	sum, err := s.RunSummary(ctx, firstRun, time.Now())
	if err != nil || !sum.Tests[0].NewError() {
		t.Errorf("the run that failed must keep its verdict: %+v, %v", sum.Tests, err)
	}

	list, err := s.QuarantineList(ctx, QuarantineFilter{Suite: "api"}, time.Now())
	want := []string{junit.Fingerprint("connection reset"), junit.Fingerprint("timeout after 1s")}
	slices.Sort(want)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].KnownFailures, want) {
		t.Errorf("list = %+v, %v; want errors %v", list, err, want)
	}
	d, err := s.Test(ctx, list[0].TestID, 10, time.Now())
	if err != nil || len(d.Samples) == 0 || !d.Samples[0].Known {
		t.Errorf("samples = %+v, %v; want the newest one known", d.Samples, err)
	}
}

func TestKnownFailuresAreBounded(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{res("a", junit.Passed, 1, 0, "")}); err != nil {
		t.Fatal(err)
	}
	err := s.tx(ctx, func(tx *transaction) error {
		for i := range maxKnownFailures + 5 {
			if err := learn(ctx, tx, 1, []string{fmt.Sprintf("%016x", i)}, learnedFromEvidence); err != nil {
				return err
			}
		}
		return learn(ctx, tx, 1, []string{"accepted"}, learnedFromQuarantine)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "known_failures"); n != maxKnownFailures+1 {
		t.Errorf("%d errors kept, want %d", n, maxKnownFailures+1)
	}
}

// Without a pass on the same commit, only an error that came back counts.
func TestFlipsProveOnlyErrorsThatComeBack(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i := range 40 {
		r := res("a", junit.Passed, 1, 0, "")
		switch {
		case i == 13:
			r = res("a", junit.Failed, 1, 1, "real bug")
		case i%8 == 3:
			r = res("a", junit.Failed, 1, 1, "lock timeout")
		}
		if _, err := s.Ingest(ctx, run(i, fmt.Sprint("s", i)), []junit.Result{r}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Rescore(ctx, t0.Add(41*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	known, err := s.knownErrors(ctx, []int64{1})
	later := time.Now().Add(time.Hour)
	if err != nil || !known.covers(1, junit.Fingerprint("lock timeout"), later) || known.covers(1, junit.Fingerprint("real bug"), later) {
		t.Errorf("known = %+v, %v", known, err)
	}
}

func TestEveryAttemptMustBeKnown(t *testing.T) {
	known := knownErrors{1: {"a": {from: learnedFromQuarantine}, "b": {from: learnedFromQuarantine}}}
	for fp, want := range map[string]bool{"a": true, "a,b": true, "a,c": false, "c": false, "": false} {
		if got := known.covers(1, fp, t0); got != want {
			t.Errorf("covers(%q) = %v", fp, got)
		}
	}
}

// Entries made before mute-known existed keep muting everything.
func TestMigrationKeepsQuarantine(t *testing.T) {
	s, ctx := open(t), context.Background()
	if s.db.postgres {
		t.Skip("only SQLite rebuilds the table")
	}
	if _, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{res("a", junit.Failed, 1, 1, "x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE known_failures; DROP TABLE quarantine;
		CREATE TABLE quarantine (test_id INTEGER PRIMARY KEY REFERENCES tests(id), mode TEXT NOT NULL CHECK (mode IN ('mute', 'skip')),
			source TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', owner TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER);
		INSERT INTO quarantine VALUES (1, 'mute', 'manual', 'race', '@me', 5, NULL);
		DELETE FROM schema_migrations WHERE version = '0006_known_failures'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := s.QuarantineList(ctx, QuarantineFilter{}, t0)
	if err != nil || len(list) != 1 || list[0].Mode != ModeMute || list[0].Owner != "@me" || list[0].CreatedAt.UnixMilli() != 5 {
		t.Errorf("list = %+v, %v", list, err)
	}
	sum, err := s.RunSummary(ctx, 1, t0)
	if err != nil || !sum.Tests[0].Muted() {
		t.Errorf("summary = %+v, %v; want muted", sum.Tests, err)
	}
}
