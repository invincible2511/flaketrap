package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

// Scoring takes shortcuts for tests with equal histories. They must not change
// any status, whatever the tests did.
func TestRescoreEqualsEvaluatingEachTest(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	cfg, protected := score.DefaultConfig(), ProtectedBranches([]string{"main"})
	for seed := range uint64(3) {
		rnd := rand.New(rand.NewPCG(seed, 1))
		suite := fmt.Sprintf("suite-%d", seed)
		// How often a test fails, how often it is missing, and how often its
		// attempts are repeated, in percent. From run 30 on nothing fails, and
		// tests that failed have the same history as those that never did.
		tests := make([][3]int, 40)
		for i := range tests {
			tests[i] = [][3]int{{0, 0, 0}, {0, 0, 0}, {0, 30, 0}, {40, 0, 30}, {100, 0, 0}, {3, 0, 0}, {0, 0, 20}}[rnd.IntN(7)]
		}
		for i := range 60 {
			r := Run{Repo: "o/r", Suite: suite, SHA: fmt.Sprintf("%d-%d", seed, i/2), Branch: []string{"main", "main", "topic"}[rnd.IntN(3)],
				Variant: []string{"", "arm"}[rnd.IntN(2)], StartedAt: t0.Add(time.Duration(i*8) * time.Hour), IdemKey: fmt.Sprintf("%d-%d", seed, i),
				Cancelled: rnd.IntN(10) == 0}
			var results []junit.Result
			for n, p := range tests {
				if rnd.IntN(100) < p[1] {
					continue
				}
				out, attempts, failed := junit.Passed, 1, 0
				if i < 30 && rnd.IntN(100) < p[0] {
					out, failed = junit.Failed, 1
				}
				if rnd.IntN(100) < p[2] && (i < 30 || p[0] == 0) {
					attempts++
				}
				if failed < attempts {
					out = junit.Passed
				}
				results = append(results, res(fmt.Sprintf("T%d", n), out, attempts, failed, "boom"))
			}
			if _, err := st.Ingest(ctx, r, results); err != nil {
				t.Fatal(err)
			}
		}
	}

	states := map[score.State]int{}
	// Later passes see older statuses, and results that left the window. On day
	// 25 only passes are left, too few of them for a FLAKY test to recover.
	for _, day := range []int{8, 11, 16, 20, 25, 40} {
		now := t0.Add(time.Duration(day) * 24 * time.Hour)
		prev, err := st.loadStatuses(ctx, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		runs, _, err := st.runsBetween(ctx, now.Add(-cfg.Window), now.Add(clockSkew), protected, nil)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := st.db.QueryContext(ctx, `SELECT test_id, variant, run_id, attempts, failed_attempts FROM results`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		obs := map[statusKey][]score.Observation{}
		for k := range prev {
			obs[k] = nil
		}
		for rows.Next() {
			var (
				k   statusKey
				run int64
				o   score.Observation
			)
			if err := rows.Scan(&k.testID, &k.variant, &run, &o.Attempts, &o.FailedAttempts); err != nil {
				t.Fatal(err)
			}
			if r, ok := runs[run]; ok {
				r.Attempts, r.FailedAttempts = o.Attempts, o.FailedAttempts
				obs[k] = append(obs[k], r)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}

		if n, err := st.Rescore(ctx, now, cfg, protected); err != nil || n != len(obs) {
			t.Fatalf("day %d: scored %d of %d, error %v", day, n, len(obs), err)
		}
		for k, o := range obs {
			var before *score.Status
			if p, ok := prev[k]; ok {
				before = &p
			}
			want := score.Evaluate(o, before, now, cfg)
			var state string
			var got score.Status
			var since int64
			if err := st.db.QueryRowContext(ctx, `SELECT state, score, runs, red_runs, commits, mixed_commits, flips, since FROM test_status
				WHERE test_id = ? AND variant = ?`, k.testID, k.variant).Scan(&state, &got.Score, &got.Runs, &got.RedRuns, &got.Commits,
				&got.MixedCommits, &got.Flips, &since); err != nil {
				t.Fatal(err)
			}
			if state != string(want.State) || got.Score != want.Score || got.Runs != want.Runs || got.RedRuns != want.RedRuns || got.Commits != want.Commits ||
				got.MixedCommits != want.MixedCommits || got.Flips != want.Flips || since != want.Since.UnixMilli() {
				t.Errorf("day %d, %v: got %s %+v since %d, want %+v", day, k, state, got, since, want)
			}
			states[want.State]++
		}
	}
	for _, s := range []score.State{score.Healthy, score.Flaky, score.Broken, score.New, score.Inactive} {
		if states[s] == 0 {
			t.Errorf("no test was %s, so the comparison proves little: %v", s, states)
		}
	}
}
