// Package score classifies a test as NEW, HEALTHY, FLAKY or BROKEN from its
// recent run history. It is pure: no I/O, no clock, no shared state.
package score

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"time"
)

// State is a test's classification for one variant.
type State string

const (
	New     State = "NEW"
	Healthy State = "HEALTHY"
	Flaky   State = "FLAKY"
	Broken  State = "BROKEN"
	// Inactive means no runs in the window: the test was deleted, renamed
	// or skipped, so old evidence no longer describes it.
	Inactive State = "INACTIVE"
)

// Observation is one test result in one run.
type Observation struct {
	RunID string
	SHA   string
	// Tree is the git tree of SHA, if known. A squashed or rebased commit with
	// the same files has the same tree, so it is the same code.
	Tree string
	// Branch orders flips; flips are only counted within one branch.
	Branch string
	// Protected is true for runs on a protected branch (not a PR). Only
	// these produce flips and BROKEN evidence.
	Protected bool
	// Time is when the run happened; it drives decay and the window.
	Time time.Time
	// CommitTime orders a branch's runs for flips when every run on that
	// branch has one; otherwise Time does, so the two clocks never mix.
	CommitTime     time.Time
	Attempts       int
	FailedAttempts int
	InfraExcluded  bool
	Cancelled      bool
}

// red reports whether the test failed on every attempt, which is what
// turns a build red.
func (o Observation) red() bool { return o.Attempts > 0 && o.FailedAttempts >= o.Attempts }

// code identifies the code under test, or is "" if nothing is known about it.
func (o Observation) code() string { return cmp.Or(o.Tree, o.SHA) }

// Config holds the thresholds from the design. Use DefaultConfig.
type Config struct {
	Window   time.Duration
	HalfLife time.Duration
	Z        float64

	MinRuns int

	FlakyMixedCommits int
	FlakyFlips        int
	FlakyFlipRateLB   float64
	FlakyFlipMinRuns  int

	BrokenLastRuns   int
	BrokenFailRateLB float64
	BrokenMinRuns    int

	RecoverAfter time.Duration
	RecoverRuns  int
}

// DefaultConfig returns the documented defaults.
func DefaultConfig() Config {
	const day = 24 * time.Hour
	return Config{
		Window:            14 * day,
		HalfLife:          7 * day,
		Z:                 1.96,
		MinRuns:           5,
		FlakyMixedCommits: 2,
		FlakyFlips:        3,
		FlakyFlipRateLB:   0.05,
		FlakyFlipMinRuns:  20,
		BrokenLastRuns:    3,
		BrokenFailRateLB:  0.9,
		BrokenMinRuns:     10,
		RecoverAfter:      7 * day,
		RecoverRuns:       20,
	}
}

// Status is the evaluation of one test and variant.
type Status struct {
	State State `json:"state"`
	// Score is the Wilson lower bound of the decayed evidence rate.
	Score float64 `json:"score"`
	// Rank orders the report: Score times the runs the test turned red.
	Rank         float64   `json:"rank"`
	Runs         int       `json:"runs"`
	RedRuns      int       `json:"red_runs"`
	Commits      int       `json:"commits"`
	MixedCommits int       `json:"mixed_commits"`
	Flips        int       `json:"flips"`
	LastEvidence time.Time `json:"last_evidence,omitzero"`
	Since        time.Time `json:"since"`

	// byFlips is set when flips alone make the test FLAKY.
	byFlips bool
}

// InfraExcluded applies the mass-failure rule: an upload where at least 80%
// of 10 or more tests failed is treated as an infrastructure failure.
func InfraExcluded(total, failed int) bool {
	return total >= 10 && failed*5 >= total*4
}

// WilsonLower is the lower bound of the Wilson score interval for a rate p
// over n trials. It returns 0 when n is not positive.
func WilsonLower(p, n, z float64) float64 {
	if n <= 0 {
		return 0
	}
	p = clamp01(p)
	z2 := z * z
	lb := (p + z2/(2*n) - z*math.Sqrt(p*(1-p)/n+z2/(4*n*n))) / (1 + z2/n)
	return clamp01(lb)
}

func clamp01(x float64) float64 {
	switch {
	case x < 0 || math.IsNaN(x):
		return 0
	case x > 1:
		return 1
	}
	return x
}

// commit sums up the runs of one commit.
type commit struct {
	code             string
	attempts, failed int
	w                float64
	latest           time.Time
}

func (c *commit) mixed() bool { return c.failed > 0 && c.failed < c.attempts }

// mergeSameCode turns commits with the same code into one if only together
// they failed and passed. Otherwise they stay apart, so that knowing the tree
// never takes evidence away.
func mergeSameCode(commits map[string]*commit, keys []string) []*commit {
	groups := map[string][]*commit{}
	var codes []string
	for _, key := range keys {
		c := commits[key]
		if groups[c.code] == nil {
			codes = append(codes, c.code)
		}
		groups[c.code] = append(groups[c.code], c)
	}
	var out []*commit
	for _, code := range codes {
		group := groups[code]
		all := &commit{code: code}
		for _, c := range group {
			all.attempts += c.attempts
			all.failed += c.failed
			all.w = math.Max(all.w, c.w)
			if c.latest.After(all.latest) {
				all.latest = c.latest
			}
		}
		if all.mixed() && !slices.ContainsFunc(group, (*commit).mixed) {
			group = []*commit{all}
		}
		out = append(out, group...)
	}
	return out
}

// Evaluate classifies one test and variant. prev is the stored status, or
// nil for a test never evaluated; it provides hysteresis for FLAKY.
// Evaluate does not modify obs and its result does not depend on the order
// of obs or on duplicate run IDs.
func Evaluate(obs []Observation, prev *Status, now time.Time, cfg Config) Status {
	runs := usable(obs, now, cfg.Window)
	weight := func(o Observation) float64 {
		age := now.Sub(o.Time)
		if age < 0 {
			age = 0
		}
		return math.Exp2(-float64(age) / float64(cfg.HalfLife))
	}

	var st Status
	var lastEvidence time.Time
	note := func(t time.Time) {
		if t.After(lastEvidence) {
			lastEvidence = t
		}
	}

	// Mixed commits: a SHA with at least one failed and one passed attempt,
	// within or across runs, on any branch.
	commits := map[string]*commit{}
	var commitKeys []string
	for _, o := range runs {
		st.Runs++
		if o.red() {
			st.RedRuns++
		}
		key := cmp.Or(o.SHA, o.Tree, "run:"+o.RunID)
		c := commits[key]
		if c == nil {
			c = &commit{code: cmp.Or(o.code(), key)}
			commits[key] = c
			commitKeys = append(commitKeys, key)
		}
		c.attempts += o.Attempts
		c.failed += o.FailedAttempts
		c.w = math.Max(c.w, weight(o))
		if o.Time.After(c.latest) {
			c.latest = o.Time
		}
	}
	var nW, kW float64
	for _, c := range mergeSameCode(commits, commitKeys) {
		st.Commits++
		nW += c.w
		if c.mixed() {
			st.MixedCommits++
			kW += c.w
			note(c.latest)
		}
	}

	// Flips: pass/fail changes between consecutive protected runs of one
	// branch. PR runs never flip, so fixing a test across PR commits is not
	// evidence.
	byBranch := map[string][]Observation{}
	var protected []Observation
	var branches []string
	for _, o := range runs {
		if o.Protected {
			if byBranch[o.Branch] == nil {
				branches = append(branches, o.Branch)
			}
			byBranch[o.Branch] = append(byBranch[o.Branch], o)
			protected = append(protected, o)
		}
	}
	sort.Strings(branches)
	transitions := 0
	for _, b := range branches {
		seq := byCommitTime(byBranch[b])
		for i := 1; i < len(seq); i++ {
			transitions++
			if seq[i].red() != seq[i-1].red() {
				st.Flips++
				kW += weight(seq[i])
				note(seq[i].Time)
			}
		}
	}

	if nW > 0 {
		st.Score = WilsonLower(kW/nW, nW, cfg.Z)
	}
	st.Rank = st.Score * float64(st.RedRuns)
	st.LastEvidence = lastEvidence

	flips := st.Flips >= cfg.FlakyFlips && len(protected) >= cfg.FlakyFlipMinRuns &&
		WilsonLower(float64(st.Flips)/float64(transitions), float64(transitions), cfg.Z) >= cfg.FlakyFlipRateLB
	flaky := flips || st.MixedCommits >= cfg.FlakyMixedCommits

	broken := false
	if n := len(protected); n >= cfg.BrokenLastRuns && cfg.BrokenLastRuns > 0 {
		broken = true
		for _, o := range protected[n-cfg.BrokenLastRuns:] {
			if !o.red() {
				broken = false
				break
			}
		}
	}
	if n := len(protected); !broken && n >= cfg.BrokenMinRuns {
		red := 0
		for _, o := range protected {
			if o.red() {
				red++
			}
		}
		broken = WilsonLower(float64(red)/float64(n), float64(n), cfg.Z) >= cfg.BrokenFailRateLB
	}

	enough := st.Runs >= cfg.MinRuns
	st.byFlips = enough && flips && !broken && st.MixedCommits < cfg.FlakyMixedCommits
	switch {
	case st.Runs == 0:
		st.State = Inactive
	case enough && broken:
		st.State = Broken
	case enough && flaky:
		st.State = Flaky
	case prev != nil && prev.State == Flaky && !recovered(runs, lastEvidence, now, cfg):
		st.State = Flaky
	case !enough:
		st.State = New
	default:
		st.State = Healthy
	}

	return st.Following(prev, now)
}

// Following returns st as evaluated now, after prev: Since is when the state
// began. For runs that all passed, this is all that prev changes, unless it is
// FLAKY.
func (st Status) Following(prev *Status, now time.Time) Status {
	st.Since = now
	if prev != nil && prev.State == st.State && !prev.Since.IsZero() {
		st.Since = prev.Since
	}
	return st
}

// Proven marks a failure that the code did not cause: the test also passed on
// the same commit.
const Proven = 0

// Flakes returns the failed runs that can show which errors are flaky, by run
// ID. The value is Proven, or for a test that is FLAKY because it keeps
// flipping, a number for the period without a pass that the failure belongs
// to. An error seen in two such periods came back after a pass, so it is flaky
// too. One period proves nothing: it can be a bug that was fixed.
func Flakes(obs []Observation, st Status, now time.Time, cfg Config) map[string]int {
	if st.MixedCommits == 0 && !st.byFlips {
		return nil
	}
	runs := usable(obs, now, cfg.Window)
	passed := map[string]bool{}
	byBranch := map[string][]Observation{}
	for _, o := range runs {
		if o.code() != "" && o.FailedAttempts < o.Attempts {
			passed[o.code()] = true
		}
		if o.Protected && st.byFlips {
			byBranch[o.Branch] = append(byBranch[o.Branch], o)
		}
	}
	out := map[string]int{}
	period := Proven
	for _, seq := range byBranch {
		red := false
		for _, o := range byCommitTime(seq) {
			if o.red() {
				if !red {
					period++
				}
				out[o.RunID] = period
			}
			red = o.red()
		}
	}
	for _, o := range runs {
		if o.FailedAttempts > 0 && (!o.red() || passed[o.code()]) {
			out[o.RunID] = Proven
		}
	}
	return out
}

// BrokenBefore returns the failed runs, by run ID, whose code did not break
// the test: it is BROKEN and had already failed on a protected branch with
// other code before them, without a pass there since.
func BrokenBefore(obs []Observation, st Status, now time.Time, cfg Config) map[string]bool {
	if st.State != Broken {
		return nil
	}
	runs := usable(obs, now, cfg.Window)
	// The first failure on the branch can be the change that broke the test.
	var first Observation
	for _, o := range slices.Backward(runs) {
		if !o.Protected {
			continue
		}
		if !o.red() {
			break
		}
		first = o
	}
	if first.code() == "" {
		return nil
	}
	out := map[string]bool{}
	for _, o := range runs {
		if o.red() && o.Time.After(first.Time) && o.code() != "" && o.code() != first.code() {
			out[o.RunID] = true
		}
	}
	return out
}

// recovered implements hysteresis: a FLAKY test needs RecoverAfter and
// RecoverRuns without evidence before it is HEALTHY again. Evidence older
// than the window is at least Window old, so only the run count matters.
func recovered(runs []Observation, lastEvidence, now time.Time, cfg Config) bool {
	if !lastEvidence.IsZero() && now.Sub(lastEvidence) < cfg.RecoverAfter {
		return false
	}
	after := 0
	for _, o := range runs {
		if o.Time.After(lastEvidence) {
			after++
		}
	}
	return after >= cfg.RecoverRuns
}

// byCommitTime reorders one branch's runs, already in run-time order, by
// commit time when every run has one.
func byCommitTime(seq []Observation) []Observation {
	for _, o := range seq {
		if o.CommitTime.IsZero() {
			return seq
		}
	}
	sort.SliceStable(seq, func(i, j int) bool { return seq[i].CommitTime.Before(seq[j].CommitTime) })
	return seq
}

// usable drops runs that carry no evidence, deduplicates re-uploads by run
// ID and sorts the rest into a canonical order.
func usable(obs []Observation, now time.Time, window time.Duration) []Observation {
	out := make([]Observation, 0, len(obs))
	for _, o := range obs {
		if o.Cancelled || o.InfraExcluded || o.Attempts <= 0 || now.Sub(o.Time) > window {
			continue
		}
		if o.FailedAttempts < 0 {
			o.FailedAttempts = 0
		}
		if o.FailedAttempts > o.Attempts {
			o.FailedAttempts = o.Attempts
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.Time.Equal(b.Time) {
			return a.Time.Before(b.Time)
		}
		if !a.CommitTime.Equal(b.CommitTime) {
			return a.CommitTime.Before(b.CommitTime)
		}
		return a.RunID < b.RunID
	})
	ids := map[string]bool{}
	dedup := out[:0]
	for _, o := range out {
		if o.RunID != "" {
			if ids[o.RunID] {
				continue
			}
			ids[o.RunID] = true
		}
		dedup = append(dedup, o)
	}
	return dedup
}
