package score

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"strconv"
	"testing"
	"testing/quick"
	"time"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// obs builds a run hoursAgo hours before now. Protected runs are on main, others
// on a PR branch.
func obs(id int, sha string, hoursAgo float64, protected bool, attempts, failed int) Observation {
	branch := "pr-1"
	if protected {
		branch = "main"
	}
	return Observation{
		RunID:          fmt.Sprintf("r%d", id),
		SHA:            sha,
		Branch:         branch,
		Protected:      protected,
		Time:           now.Add(-time.Duration(hoursAgo * float64(time.Hour))),
		Attempts:       attempts,
		FailedAttempts: failed,
	}
}

// series returns n protected runs on distinct SHAs, oldest first, one hour
// apart, using pattern to choose (attempts, failed) for run i.
func series(n int, pattern func(i int) (int, int)) []Observation {
	out := make([]Observation, n)
	for i := range n {
		a, f := pattern(i)
		out[i] = obs(i, fmt.Sprintf("sha%d", i), float64(n-i), true, a, f)
	}
	return out
}

func pass(int) (int, int) { return 1, 0 }

func TestEvaluateStates(t *testing.T) {
	cfg := DefaultConfig()
	flakyPrev := &Status{State: Flaky, Since: now.Add(-20 * day)}
	tests := []struct {
		name string
		obs  []Observation
		prev *Status
		want State
	}{
		{"no runs", nil, nil, Inactive},
		{"flaky test that stopped running ages out", nil, flakyPrev, Inactive},
		{"broken test that stopped running ages out", series(3, pass)[:0], &Status{State: Broken}, Inactive},
		{"four passes is new", series(4, pass), nil, New},
		{"always passes", series(10, pass), nil, Healthy},
		{"two retry-pass commits", series(6, func(i int) (int, int) {
			if i == 1 || i == 4 {
				return 2, 1
			}
			return 1, 0
		}), nil, Flaky},
		{"one retry-pass commit", series(10, func(i int) (int, int) {
			if i == 3 {
				return 2, 1
			}
			return 1, 0
		}), nil, Healthy},
		{"mixed across runs of one sha", append(series(4, pass),
			obs(10, "x", 5, true, 1, 1), obs(11, "x", 4.5, true, 1, 0),
			obs(12, "y", 3, false, 1, 1), obs(13, "y", 2.5, false, 1, 0),
		), nil, Flaky},
		{"last three protected red", series(8, func(i int) (int, int) {
			if i >= 5 {
				return 3, 3
			}
			return 1, 0
		}), nil, Broken},
		{"broken overrides flaky", series(8, func(i int) (int, int) {
			switch {
			case i == 0 || i == 1:
				return 2, 1
			case i >= 5:
				return 1, 1
			}
			return 1, 0
		}), nil, Broken},
		{"broken by failure rate", series(80, func(i int) (int, int) {
			if i == 78 {
				return 1, 0
			}
			return 1, 1
		}), nil, Broken},
		{"pr fixed across commits is not flaky", []Observation{
			obs(1, "a", 10, false, 1, 1), obs(2, "b", 9, false, 1, 1),
			obs(3, "c", 8, false, 1, 0), obs(4, "d", 7, false, 1, 0),
			obs(5, "e", 6, false, 1, 0), obs(6, "f", 5, true, 1, 0),
		}, nil, Healthy},
		{"pr failures are never broken", []Observation{
			obs(1, "a", 10, false, 1, 1), obs(2, "b", 9, false, 1, 1),
			obs(3, "c", 8, false, 1, 1), obs(4, "d", 7, false, 1, 1),
			obs(5, "e", 6, false, 1, 1),
		}, nil, Healthy},
		{"infra excluded runs ignored", func() []Observation {
			o := series(8, pass)
			for i := range 2 {
				o[i].Attempts, o[i].FailedAttempts, o[i].InfraExcluded = 2, 1, true
			}
			return o
		}(), nil, Healthy},
		{"cancelled runs ignored", func() []Observation {
			o := series(6, func(int) (int, int) { return 2, 1 })
			for i := range o {
				o[i].Cancelled = true
			}
			return o
		}(), nil, Inactive},
		{"runs outside window ignored", func() []Observation {
			o := series(6, func(int) (int, int) { return 2, 1 })
			for i := range o {
				o[i].Time = o[i].Time.Add(-15 * day)
			}
			return o
		}(), nil, Inactive},
		{"many flips on main", series(24, func(i int) (int, int) {
			if i%2 == 0 && i < 20 {
				return 1, 1
			}
			return 1, 0
		}), nil, Flaky},
		{"broke then fixed is two flips", series(12, func(i int) (int, int) {
			if i == 4 || i == 5 {
				return 1, 1
			}
			return 1, 0
		}), nil, Healthy},
		{"flips on different branches do not mix", func() []Observation {
			o := series(24, pass)
			for i := range o {
				if i%2 == 0 {
					o[i].Branch = "release"
					o[i].FailedAttempts = 1
				}
			}
			return o
		}(), nil, Healthy},
		{"hysteresis keeps flaky after recent evidence", append(series(6, pass),
			obs(50, "m", 48, true, 2, 1)), flakyPrev, Flaky},
		{"hysteresis releases after 7 days and 20 runs", append(series(25, pass),
			obs(50, "m", 10*24, true, 2, 1)), flakyPrev, Healthy},
		{"hysteresis needs 20 runs", append(series(10, pass),
			obs(50, "m", 10*24, true, 2, 1)), flakyPrev, Flaky},
		{"hysteresis with evidence aged out", series(25, pass), flakyPrev, Healthy},
		{"hysteresis holds a rarely run test", series(2, pass), flakyPrev, Flaky},
		{"healthy prev has no hysteresis", append(series(6, pass),
			obs(50, "m", 48, true, 2, 1)), &Status{State: Healthy}, Healthy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(tt.obs, tt.prev, now, cfg)
			if got.State != tt.want {
				t.Fatalf("state = %s, want %s (status %+v)", got.State, tt.want, got)
			}
		})
	}
}

func TestFlakyAgesOutAfterTheWindow(t *testing.T) {
	old := series(30, func(i int) (int, int) { return 2, i % 2 })
	for i := range old {
		old[i].Time = old[i].Time.Add(-15 * day)
	}
	prev := &Status{State: Flaky, Since: now.Add(-30 * day)}
	if got := Evaluate(old, prev, now, DefaultConfig()); got.State != Inactive || !got.Since.Equal(now) {
		t.Fatalf("got %+v, want INACTIVE since now", got)
	}
}

func TestFlipsDoNotMixCommitAndRunClocks(t *testing.T) {
	at := func(h int) time.Time { return now.Add(time.Duration(h-100) * time.Hour) }
	// In run order the results are red, pass, red, pass: 3 flips. Sorting
	// b and d by run time but a and c by far-off commit times gives 2.
	o := []Observation{
		obs(1, "a", 0, true, 1, 1), obs(2, "b", 0, true, 1, 0),
		obs(3, "c", 0, true, 1, 1), obs(4, "d", 0, true, 1, 0),
	}
	for i := range o {
		o[i].Time = at(i + 1)
	}
	o[0].CommitTime = at(200)
	o[2].CommitTime = at(-50)
	if got := Evaluate(o, nil, now, DefaultConfig()); got.Flips != 3 {
		t.Errorf("flips = %d, want 3 (runs ordered by run time)", got.Flips)
	}
	// With a commit time on every run, commit order wins: a and c red,
	// then b and d pass, is one flip.
	o[0].CommitTime, o[1].CommitTime, o[3].CommitTime = at(-60), at(-40), at(-30)
	if got := Evaluate(o, nil, now, DefaultConfig()); got.Flips != 1 {
		t.Errorf("flips = %d, want 1 (runs ordered by commit time)", got.Flips)
	}
}

func TestEvaluateEvidence(t *testing.T) {
	o := []Observation{
		obs(1, "a", 30, true, 2, 1),
		obs(2, "a", 29, true, 1, 0),
		obs(3, "b", 20, true, 1, 1),
		obs(4, "c", 10, true, 1, 0),
		obs(5, "d", 5, false, 3, 3),
	}
	got := Evaluate(o, nil, now, DefaultConfig())
	if got.Runs != 5 || got.Commits != 4 || got.MixedCommits != 1 || got.Flips != 2 || got.RedRuns != 2 {
		t.Fatalf("evidence = %+v", got)
	}
	if !got.LastEvidence.Equal(o[3].Time) {
		t.Errorf("last evidence = %v, want %v", got.LastEvidence, o[3].Time)
	}
	if got.Score <= 0 || got.Rank != got.Score*2 {
		t.Errorf("score %v rank %v", got.Score, got.Rank)
	}
}

func TestEvaluateDecayLowersOldEvidence(t *testing.T) {
	recent := series(6, func(i int) (int, int) {
		if i == 5 {
			return 2, 1
		}
		return 1, 0
	})
	old := series(6, func(i int) (int, int) {
		if i == 0 {
			return 2, 1
		}
		return 1, 0
	})
	for i := range old {
		old[i].Time = now.Add(-time.Duration(13*24-i) * time.Hour)
	}
	old[0].Time = now.Add(-13 * day)
	sr, so := Evaluate(recent, nil, now, DefaultConfig()).Score, Evaluate(old, nil, now, DefaultConfig()).Score
	if !(sr > so) {
		t.Fatalf("recent score %v should exceed old score %v", sr, so)
	}
}

func TestSinceIsKeptWhileStateHolds(t *testing.T) {
	since := now.Add(-3 * day)
	got := Evaluate(series(10, pass), &Status{State: Healthy, Since: since}, now, DefaultConfig())
	if !got.Since.Equal(since) {
		t.Errorf("since = %v, want %v", got.Since, since)
	}
	got = Evaluate(series(10, pass), &Status{State: New, Since: since}, now, DefaultConfig())
	if !got.Since.Equal(now) {
		t.Errorf("since = %v, want now", got.Since)
	}
}

func TestWilsonLower(t *testing.T) {
	tests := []struct{ p, n, want float64 }{
		{0.5, 100, 0.4038},
		{1, 10, 0.7225},
		{0, 50, 0},
		{0.3, 0, 0},
		{2, 10, 0.7225},
		{-1, 10, 0},
	}
	for _, tt := range tests {
		if got := WilsonLower(tt.p, tt.n, 1.96); math.Abs(got-tt.want) > 1e-4 {
			t.Errorf("WilsonLower(%v, %v) = %.4f, want %.4f", tt.p, tt.n, got, tt.want)
		}
	}
}

func TestInfraExcluded(t *testing.T) {
	tests := []struct {
		total, failed int
		want          bool
	}{
		{10, 8, true}, {10, 7, false}, {9, 9, false}, {100, 80, true}, {0, 0, false},
	}
	for _, tt := range tests {
		if got := InfraExcluded(tt.total, tt.failed); got != tt.want {
			t.Errorf("InfraExcluded(%d, %d) = %v", tt.total, tt.failed, got)
		}
	}
}

// randomHistory builds a reproducible random history from seed.
func randomHistory(seed int64) []Observation {
	r := rand.New(rand.NewSource(seed))
	n := r.Intn(40)
	out := make([]Observation, n)
	for i := range out {
		a := 1 + r.Intn(3)
		out[i] = obs(i, fmt.Sprintf("s%d", r.Intn(8)), r.Float64()*20*24, r.Intn(3) > 0, a, r.Intn(a+1))
		out[i].InfraExcluded = r.Intn(20) == 0
		if r.Intn(4) == 0 {
			out[i].Branch = "release"
		}
	}
	return out
}

func randomPrev(seed int64) *Status {
	states := []State{"", New, Healthy, Flaky, Broken}
	s := states[uint64(seed)%uint64(len(states))]
	if s == "" {
		return nil
	}
	return &Status{State: s, Since: now.Add(-day)}
}

func TestPropertyScoreBounds(t *testing.T) {
	f := func(seed int64) bool {
		st := Evaluate(randomHistory(seed), randomPrev(seed), now, DefaultConfig())
		return st.Score >= 0 && st.Score <= 1 && st.Rank >= 0 && !math.IsNaN(st.Score)
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
}

func TestPropertyAlwaysPassingIsNeverFlaky(t *testing.T) {
	f := func(seed int64) bool {
		h := randomHistory(seed)
		for i := range h {
			h[i].FailedAttempts = 0
		}
		for _, prev := range []*Status{nil, {State: Healthy}, {State: New}, {State: Broken}} {
			if st := Evaluate(h, prev, now, DefaultConfig()); st.State == Flaky || st.State == Broken {
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatal(err)
	}
}

func TestPropertyFailingFromSomePointIsBroken(t *testing.T) {
	f := func(seed int64) bool {
		r := rand.New(rand.NewSource(seed))
		h := series(5+r.Intn(30), func(int) (int, int) {
			a := 1 + r.Intn(3)
			return a, r.Intn(a + 1)
		})
		from := r.Intn(len(h) - 2)
		for i := from; i < len(h); i++ {
			h[i].FailedAttempts = h[i].Attempts
		}
		// BROKEN always overrides FLAKY, whatever the earlier evidence and
		// previous state.
		for _, prev := range []*Status{nil, {State: Flaky}, {State: Healthy}} {
			if Evaluate(h, prev, now, DefaultConfig()).State != Broken {
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatal(err)
	}
}

func TestPropertyOrderAndReuploadInvariant(t *testing.T) {
	f := func(seed int64) bool {
		h := randomHistory(seed)
		prev := randomPrev(seed)
		want := Evaluate(h, prev, now, DefaultConfig())

		r := rand.New(rand.NewSource(seed + 1))
		shuffled := append([]Observation(nil), h...)
		r.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		for i := range h {
			if r.Intn(3) == 0 {
				shuffled = append(shuffled, h[i])
			}
		}
		return reflect.DeepEqual(want, Evaluate(shuffled, prev, now, DefaultConfig()))
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
}

func TestFlakes(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	at := func(id int, sha string, protected bool, failed, attempts int) Observation {
		return Observation{RunID: strconv.Itoa(id), SHA: sha, Branch: "main", Protected: protected, Attempts: attempts, FailedAttempts: failed,
			Time: now.Add(time.Duration(id-100) * time.Hour)}
	}
	var flips []Observation
	for i := range 30 {
		red := 0
		if i%10 == 4 || i%10 == 5 {
			red = 1
		}
		flips = append(flips, at(i, "c"+strconv.Itoa(i), true, red, 1))
	}
	flaky := &Status{State: Flaky}
	for _, c := range []struct {
		name string
		prev *Status
		obs  []Observation
		want map[string]int
	}{
		{"passed again on the same commit", nil, []Observation{at(1, "a", false, 1, 1), at(2, "a", false, 0, 1), at(3, "b", false, 1, 1)}, map[string]int{"1": Proven}},
		{"passed on retry", nil, []Observation{at(1, "a", false, 1, 2)}, map[string]int{"1": Proven}},
		{"fixed by the next commit", nil, []Observation{at(1, "a", false, 1, 1), at(2, "b", false, 0, 1)}, nil},
		{"broken and fixed on main", nil, []Observation{at(1, "a", true, 0, 1), at(2, "b", true, 1, 1), at(3, "c", true, 0, 1)}, nil},
		{"runs without a commit", nil, []Observation{at(1, "", false, 1, 1), at(2, "", false, 0, 1), at(3, "", false, 1, 2)}, map[string]int{"3": Proven}},
		{"still FLAKY from before", flaky, []Observation{at(1, "a", true, 1, 2), at(2, "b", true, 0, 1), at(3, "c", true, 1, 1)}, map[string]int{"1": Proven}},
		{"flaky by flips", nil, append(flips, at(40, "pr", false, 1, 1)), map[string]int{"4": 1, "5": 1, "14": 2, "15": 2, "24": 3, "25": 3}},
	} {
		st := Evaluate(c.obs, c.prev, now, cfg)
		if got := Flakes(c.obs, st, now, cfg); !maps.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v (%+v)", c.name, got, c.want, st)
		}
	}
}
