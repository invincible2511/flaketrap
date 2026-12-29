package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestEndStable(t *testing.T) {
	const day = 24 * time.Hour
	type runs struct {
		variant   string
		project   string        // variant of the result, such as a Playwright browser
		from      time.Duration // relative to the quarantine
		n, failed int           // the first failed runs fail once, then pass
		cancelled bool
	}
	cases := []struct {
		name   string
		runs   []runs
		mode   string
		states map[string]score.State
		after  time.Duration
		want   int // runs in the message; 0 keeps the entry
	}{
		{name: "stable", runs: []runs{{from: -day, n: 4, failed: 2}, {from: time.Hour, n: 20}}, want: 20},
		{name: "mode mute", mode: ModeMute, runs: []runs{{from: time.Hour, n: 20}}, want: 20},
		{name: "too few runs", runs: []runs{{from: time.Hour, n: 19}}},
		{name: "passes before the quarantine do not count", runs: []runs{{from: -2 * day, n: 30}, {from: time.Hour, n: 5}}},
		{name: "quarantined too recently", runs: []runs{{from: time.Hour, n: 40}}, after: 6 * day},
		{name: "failed too recently", runs: []runs{{from: 2 * day, n: 60, failed: 1}}},
		{name: "a rare failure needs more passes", runs: []runs{{from: -2 * day, n: 49}, {from: -day, n: 1, failed: 1}, {from: time.Hour, n: 100}}},
		{name: "enough passes for a rare failure", runs: []runs{{from: -2 * day, n: 49}, {from: -day, n: 1, failed: 1}, {from: time.Hour, n: 149}}, want: 149},
		{name: "cancelled runs do not count", runs: []runs{{from: time.Hour, n: 10}, {from: day, n: 20, cancelled: true}}},
		{name: "the variant that failed has not run since", runs: []runs{{variant: "windows", from: -day, n: 4, failed: 2}, {variant: "linux", from: time.Hour, n: 40}}},
		{name: "the browser that failed has not run since", runs: []runs{{project: "webkit", from: -day, n: 4, failed: 2}, {project: "chromium", from: time.Hour, n: 40}}},
		{name: "a matrix is one run", runs: []runs{{variant: "linux", from: time.Hour, n: 10}, {variant: "windows", from: time.Hour, n: 10}}},
		{name: "every variant is stable", runs: []runs{{variant: "linux", from: time.Hour, n: 20}, {variant: "windows", from: -day, n: 4, failed: 2}, {variant: "windows", from: time.Hour, n: 25}}, want: 25},
		{name: "skip", mode: ModeSkip, runs: []runs{{from: time.Hour, n: 40}}},
		{name: "one variant is flaky", runs: []runs{{from: time.Hour, n: 40}}, states: map[string]score.State{"windows": score.Flaky}},
		{name: "one variant is inactive", runs: []runs{{from: time.Hour, n: 40}}, states: map[string]score.State{"windows": score.Inactive}, want: 40},
		{name: "not running", runs: []runs{{from: time.Hour, n: 40}}, states: map[string]score.State{"": score.Inactive}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			ctx := context.Background()
			for g, r := range tc.runs {
				for i := range r.n {
					ru := Run{Repo: "o/r", Suite: "api", SHA: fmt.Sprintf("s%d-%d", g, i), Branch: "main", Variant: r.variant,
						StartedAt: t0.Add(r.from + time.Duration(i)*time.Minute), IdemKey: fmt.Sprintf("k%d-%d", g, i), Cancelled: r.cancelled}
					result := res("a", junit.Passed, 1, 0, "")
					if i < r.failed {
						result = res("a", junit.Passed, 2, 1, "boom")
					}
					result.Variant = r.project
					if _, err := s.Ingest(ctx, ru, []junit.Result{result}); err != nil {
						t.Fatal(err)
					}
				}
			}
			setState(t, s, "a", "", score.Healthy)
			for variant, st := range tc.states {
				setState(t, s, "a", variant, st)
			}
			ref := TestRef{Suite: "api", Key: "c::a"}
			if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Mode: tc.mode, Reason: `"race"`, Owner: "@db"}, t0); err != nil {
				t.Fatal(err)
			}
			if tc.after == 0 {
				tc.after = 7 * day
			}
			now := t0.Add(tc.after)
			n, err := s.EndStable(ctx, score.DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			notices, err := s.EndedNotices(ctx, now.Add(-day))
			if err != nil {
				t.Fatal(err)
			}
			id, err := s.FindTest(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			at, passed, err := s.QuarantineEnded(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if n != 0 || len(notices) != 0 || !at.IsZero() || count(t, s, "quarantine") != 1 {
					t.Fatalf("ended %d, notices %+v, ended at %v; want the entry kept", n, notices, at)
				}
				return
			}
			if n != 1 || count(t, s, "quarantine") != 0 || !at.Equal(now) || passed != tc.want {
				t.Fatalf("ended %d at %v after %d runs, want 1 at %v after %d", n, at, passed, now, tc.want)
			}
			if len(notices) != 1 || notices[0].Key != "c::a" || notices[0].Owner != "@db" || notices[0].Reason != `"race"` || !notices[0].Since.Equal(now) {
				t.Fatalf("notices = %+v", notices)
			}

			if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref}, now); err != nil {
				t.Fatal(err)
			}
			if n, err := s.EndStable(ctx, score.DefaultConfig(), now); err != nil || n != 0 {
				t.Fatalf("quarantined again: ended %d, %v", n, err)
			}
			if notices, err = s.EndedNotices(ctx, now.Add(-day)); err != nil || len(notices) != 0 {
				t.Fatalf("quarantined again: notices %+v, %v", notices, err)
			}
			if at, _, err = s.QuarantineEnded(ctx, id); err != nil || !at.IsZero() {
				t.Fatalf("quarantined again: ended at %v, %v", at, err)
			}
			if err := s.Unquarantine(ctx, ref, "me", now); err != nil {
				t.Fatal(err)
			}
			if notices, err = s.EndedNotices(ctx, now.Add(-day)); err != nil || len(notices) != 0 {
				t.Fatalf("removed by hand: notices %+v, %v", notices, err)
			}
		})
	}
}

func TestRunsToTrust(t *testing.T) {
	for _, c := range [][3]int{{0, 0, 0}, {5, 5, 0}, {1, 2, 5}, {1, 10, 29}, {1, 50, 149}} {
		if got := runsToTrust(c[0], c[1]); got != c[2] {
			t.Errorf("runsToTrust(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}
