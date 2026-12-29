package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
)

// Cost is what failures cost that the change under test did not cause.
type Cost struct {
	// BuildsBroken counts the builds that failed only because of such
	// failures.
	BuildsBroken int `json:"builds_broken"`
	// LostMS is the time of failed attempts and of repeated runs.
	LostMS int64 `json:"lost_ms"`
	// LostEstimated is set when nobody measured how long some of the repeated
	// runs took, so that their test times were added up instead.
	LostEstimated bool `json:"lost_estimated,omitempty"`
}

// Lost returns the time lost as text, or "" if there is none.
func (c Cost) Lost() string {
	if c.LostMS <= 0 {
		return ""
	}
	var s string
	switch d := time.Duration(c.LostMS) * time.Millisecond; {
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		s = fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		s = fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		s = fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	if c.LostEstimated {
		s = "~" + s
	}
	return s
}

const (
	causeFlaky  = "flaky"
	causeBroken = "broken"
)

// markMuted records which failures of a run quarantine mutes at time now.
func markMuted(ctx context.Context, tx *transaction, runID int64, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.test_id, r.variant, r.failure_fp, q.mode
		FROM results r JOIN tests t ON t.id = r.test_id JOIN quarantine q ON q.test_id = r.test_id
		WHERE r.run_id = ? AND r.outcome = 'failed' AND (q.expires_at IS NULL OR q.expires_at > ?) AND NOT `+brokenSQL,
		runID, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("muted failures: %w", err)
	}
	defer rows.Close()
	type failure struct {
		statusKey
		fp string
	}
	var muted, perhaps []failure
	var ids []int64
	for rows.Next() {
		var (
			f    failure
			mode string
		)
		if err := rows.Scan(&f.testID, &f.variant, &f.fp, &mode); err != nil {
			return fmt.Errorf("scan muted failure: %w", err)
		}
		if mode != ModeMuteKnown {
			muted = append(muted, f)
			continue
		}
		perhaps = append(perhaps, f)
		ids = append(ids, f.testID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("muted failures: %w", err)
	}
	rows.Close()
	known, err := readKnownErrors(ctx, tx, tx.postgres, ids)
	if err != nil {
		return err
	}
	for _, f := range perhaps {
		if known.covers(f.testID, f.fp, now) {
			muted = append(muted, f)
		}
	}
	for _, f := range muted {
		if _, err := tx.ExecContext(ctx, `UPDATE results SET muted = ? WHERE run_id = ? AND test_id = ? AND variant = ?`,
			true, runID, f.testID, f.variant); err != nil {
			return fmt.Errorf("mark muted failure: %w", err)
		}
	}
	return nil
}

// writeCauses records why tests failed in runs, where the change is not to
// blame. It is stored because what shows it can leave the scoring window.
// Flaky failures stay flaky; whether a test was broken before can change while
// uploads arrive late. first is the lowest run, and subset limits the tests.
func (s *Store) writeCauses(ctx context.Context, runs map[int64]score.Observation, first int64, subset string, subArgs []any,
	flakes map[statusKey]map[string]int, broken map[statusKey]map[string]bool) error {
	// The plus keeps SQLite from reading all results of these runs instead of
	// the index of failures.
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, test_id, variant, failure_fp, cause,
			(SELECT ru.created_at FROM runs ru WHERE ru.id = run_id)
		FROM results WHERE failed_attempts > 0 AND cause <> 'flaky' AND +run_id >= ?`+subset, append([]any{first}, subArgs...)...)
	if err != nil {
		return fmt.Errorf("store: failures without a cause: %w", err)
	}
	defer rows.Close()
	type failure struct {
		statusKey
		run, created int64
		fp, cause    string
	}
	var failures []failure
	tests := map[int64]bool{}
	for rows.Next() {
		var f failure
		if err := rows.Scan(&f.run, &f.testID, &f.variant, &f.fp, &f.cause, &f.created); err != nil {
			return fmt.Errorf("store: scan failure: %w", err)
		}
		if _, ok := runs[f.run]; !ok {
			continue
		}
		failures = append(failures, f)
		tests[f.testID] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: failures without a cause: %w", err)
	}
	known, err := s.knownErrors(ctx, sortedKeys(tests))
	if err != nil {
		return err
	}
	var changed []failure
	for _, f := range failures {
		run, old := strconv.FormatInt(f.run, 10), f.cause
		period, listed := flakes[f.statusKey][run]
		switch {
		case listed && period == score.Proven, known.explains(f.testID, f.fp, time.UnixMilli(f.created)):
			f.cause = causeFlaky
		case broken[f.statusKey][run]:
			f.cause = causeBroken
		default:
			f.cause = ""
		}
		if f.cause != old {
			changed = append(changed, f)
		}
	}
	failures = changed
	slices.SortFunc(failures, func(a, b failure) int {
		return cmp.Or(cmp.Compare(a.run, b.run), cmp.Compare(a.testID, b.testID), cmp.Compare(a.variant, b.variant))
	})
	for batch := range slices.Chunk(failures, statusBatch) {
		err := s.tx(ctx, func(tx *transaction) error {
			if tx.postgres {
				var runs, tests []int64
				var variants, causes []string
				for _, f := range batch {
					runs, tests = append(runs, f.run), append(tests, f.testID)
					variants, causes = append(variants, f.variant), append(causes, f.cause)
				}
				_, err := tx.ExecContext(ctx, `UPDATE results r SET cause = u.cause
					FROM unnest(?::bigint[], ?::bigint[], ?::text[], ?::text[]) AS u(run_id, test_id, variant, cause)
					WHERE r.run_id = u.run_id AND r.test_id = u.test_id AND r.variant = u.variant`, runs, tests, variants, causes)
				return err
			}
			stmt, err := tx.PrepareContext(ctx, `UPDATE results SET cause = ? WHERE run_id = ? AND test_id = ? AND variant = ?`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, f := range batch {
				if _, err := stmt.ExecContext(ctx, f.cause, f.run, f.testID, f.variant); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("store: write causes: %w", err)
		}
	}
	return nil
}

// costRun is a run as far as its cost goes.
type costRun struct {
	id, repo, suite int64
	// ci is the CI run. Without one it stands for the commit, because uploads
	// of the same commit can belong together.
	ci      string
	attempt int
	variant string
	// void runs were cancelled or hit an outage.
	void     bool
	started  int64
	duration int64
}

// build is one attempt of a CI run, with all its suites.
type build struct {
	repo    int64
	ci      string
	attempt int
	// run is set when neither the CI run nor the commit is known.
	run int64
}

func (r costRun) build() build {
	if r.ci == "" {
		return build{repo: r.repo, run: r.id}
	}
	return build{repo: r.repo, ci: r.ci, attempt: r.attempt}
}

// costFailure is a result with a failed attempt.
type costFailure struct {
	statusKey
	key string
	run int64
	// red is set when no attempt passed.
	red, muted bool
	cause      string
	// lost is the time of the failed attempts.
	lost float64
}

// sameTests are the runs of one CI run that can repeat each other.
type sameTests struct {
	suite       int64
	ci, variant string
}

func (r costRun) sameTests() sameTests { return sameTests{r.suite, r.ci, r.variant} }

type resultKey struct {
	run int64
	statusKey
}

// costs is the input for adding up what flaky tests cost.
type costs struct {
	runs     map[int64]costRun
	failures []costFailure
	// siblings lists runs by attempt and time.
	siblings map[sameTests][]int64
	// passed says, for tests that broke a build, whether they passed in the
	// other runs of the same CI run. A test that did not run there is missing.
	passed map[resultKey]bool
}

func newCosts(runs map[int64]costRun, failures []costFailure) *costs {
	c := &costs{runs: runs, failures: failures, siblings: map[sameTests][]int64{}}
	for id, r := range runs {
		if r.ci != "" {
			c.siblings[r.sameTests()] = append(c.siblings[r.sameTests()], id)
		}
	}
	// The time of a Go test includes its subtests.
	type parent struct {
		run          int64
		variant, key string
	}
	parents := map[parent]bool{}
	for _, f := range failures {
		if f.lost > 0 {
			for key := range parentKeys(f.key) {
				parents[parent{f.run, f.variant, key}] = true
			}
		}
	}
	for i, f := range failures {
		if parents[parent{f.run, f.variant, f.key}] {
			failures[i].lost = 0
		}
	}
	for _, ids := range c.siblings {
		slices.SortFunc(ids, func(a, b int64) int {
			x, y := runs[a], runs[b]
			return cmp.Or(cmp.Compare(x.attempt, y.attempt), cmp.Compare(x.started, y.started), cmp.Compare(a, b))
		})
	}
	return c
}

// breaks reports whether f can have broken its build by itself.
func (c *costs) breaks(f costFailure) bool {
	r, ok := c.runs[f.run]
	return ok && !r.void && f.red && !f.muted
}

// parentKeys returns the keys of the tests that a Go subtest is in.
func parentKeys(key string) iter.Seq[string] {
	return func(yield func(string) bool) {
		// The package before the name has slashes too.
		start := max(0, strings.Index(key, "::"))
		for i := len(key) - 1; i > start; i-- {
			if key[i] == '/' && !yield(key[:i]) {
				return
			}
		}
	}
}

// unclear returns the runs and tests, in pairs, that passed has to know about.
func (c *costs) unclear() [][2]int64 {
	pairs := map[[2]int64]bool{}
	for _, f := range c.failures {
		if !c.breaks(f) || f.cause == "" {
			continue
		}
		for _, id := range c.siblings[c.runs[f.run].sameTests()] {
			if id != f.run && !c.runs[id].void {
				pairs[[2]int64{id, f.testID}] = true
			}
		}
	}
	return slices.SortedFunc(maps.Keys(pairs), func(a, b [2]int64) int { return slices.Compare(a[:], b[:]) })
}

type brokenBuild struct {
	void bool
	// blamed is set when a failure may come from the change.
	blamed   bool
	started  int64
	suites   map[int64]bool
	culprits []costFailure
}

func (c *costs) builds() map[build]*brokenBuild {
	out := map[build]*brokenBuild{}
	for _, r := range c.runs {
		b := out[r.build()]
		if b == nil {
			b = &brokenBuild{started: r.started, suites: map[int64]bool{}}
			out[r.build()] = b
		}
		b.void = b.void || r.void
		b.started = min(b.started, r.started)
		b.suites[r.suite] = true
	}
	for _, f := range c.failures {
		if !c.breaks(f) {
			continue
		}
		r := c.runs[f.run]
		// A step of the CI job may have tried again.
		if slices.ContainsFunc(c.siblings[r.sameTests()], func(id int64) bool {
			return c.runs[id].attempt == r.attempt && c.passed[resultKey{id, f.statusKey}]
		}) {
			continue
		}
		b := out[r.build()]
		b.blamed = b.blamed || f.cause == ""
		b.culprits = append(b.culprits, f)
	}
	c.carryOver(out)
	return out
}

// carryOver looks at the attempts before each build. When only one job runs
// again, the others still fail the CI run.
func (c *costs) carryOver(builds map[build]*brokenBuild) {
	attempts := map[build][]build{}
	for k := range builds {
		if k.ci != "" {
			all := build{repo: k.repo, ci: k.ci}
			attempts[all] = append(attempts[all], k)
		}
	}
	void := map[build][]costRun{}
	for _, r := range c.runs {
		if r.void && r.ci != "" {
			all := build{repo: r.repo, ci: r.ci}
			void[all] = append(void[all], r)
		}
	}
	for all, keys := range attempts {
		slices.SortFunc(keys, func(a, b build) int { return cmp.Compare(a.attempt, b.attempt) })
		blamed := false
		for _, k := range keys {
			b := builds[k]
			// A failure that a later attempt explains has a cause by now.
			b.blamed = b.blamed || blamed
			blamed = b.blamed
			for _, r := range void[all] {
				again := slices.ContainsFunc(c.siblings[r.sameTests()], func(id int64) bool {
					return c.runs[id].attempt > r.attempt && c.runs[id].attempt <= k.attempt
				})
				b.void = b.void || r.attempt < k.attempt && !again
			}
		}
	}
}

// repeats returns the runs that somebody started because tests broke a build
// for no reason in the change, with these tests.
func (c *costs) repeats(builds map[build]*brokenBuild) map[int64][]statusKey {
	out := map[int64][]statusKey{}
	for _, b := range builds {
		if !b.broken() {
			continue
		}
		for _, f := range b.culprits {
			r := c.runs[f.run]
			for _, id := range c.siblings[r.sameTests()] {
				if c.runs[id].attempt <= r.attempt {
					continue
				}
				if _, ran := c.passed[resultKey{id, f.statusKey}]; !ran {
					continue
				}
				if !slices.Contains(out[id], f.statusKey) {
					out[id] = append(out[id], f.statusKey)
				}
				break
			}
		}
	}
	return out
}

func (b *brokenBuild) broken() bool { return !b.void && !b.blamed && len(b.culprits) > 0 }

type costDay struct {
	repo int64
	// suite is 0 for the whole repository.
	suite, day int64
}

type dayCost struct {
	builds, broken int
	lost           float64
	estimated      bool
}

const dayMS = int64(24 * time.Hour / time.Millisecond)

func dayOf(ms int64) int64 { return ms - ms%dayMS }

// add sums up the costs from the time from on. estimated holds the added test
// times of repeated runs that nobody measured.
func (c *costs) add(builds map[build]*brokenBuild, repeats map[int64][]statusKey, estimated map[int64]int64, from int64) (map[statusKey]Cost, map[costDay]dayCost) {
	type testCost struct {
		dayCost
		in map[build]bool
	}
	tests, days := map[statusKey]*testCost{}, map[costDay]dayCost{}
	test := func(k statusKey) *testCost {
		if tests[k] == nil {
			tests[k] = &testCost{in: map[build]bool{}}
		}
		return tests[k]
	}
	onDay := func(repo, suite, at int64, f func(*dayCost)) {
		for _, su := range []int64{0, suite} {
			k := costDay{repo, su, dayOf(at)}
			d := days[k]
			f(&d)
			days[k] = d
		}
	}
	for key, b := range builds {
		if b.void || b.started < from {
			continue
		}
		broken := map[int64]bool{}
		if b.broken() {
			for _, f := range b.culprits {
				test(f.statusKey).in[key] = true
				broken[c.runs[f.run].suite] = true
			}
		}
		b.suites[0] = true
		broken[0] = len(broken) > 0
		for su := range b.suites {
			k := costDay{key.repo, su, dayOf(b.started)}
			d := days[k]
			d.builds++
			if broken[su] {
				d.broken++
			}
			days[k] = d
		}
	}
	for _, f := range c.failures {
		r, ok := c.runs[f.run]
		// The time of a repeated run is counted as a whole.
		if !ok || r.void || r.started < from || f.cause == "" || f.lost <= 0 || repeats[f.run] != nil {
			continue
		}
		test(f.statusKey).lost += f.lost
		onDay(r.repo, r.suite, r.started, func(d *dayCost) { d.lost += f.lost })
	}
	for id, by := range repeats {
		r := c.runs[id]
		if r.started < from {
			continue
		}
		took, guess := float64(r.duration), r.duration == 0
		if guess {
			took = float64(estimated[id])
		}
		if took == 0 {
			continue
		}
		for _, k := range by {
			t := test(k)
			t.lost += took / float64(len(by))
			t.estimated = t.estimated || guess
		}
		onDay(r.repo, r.suite, r.started, func(d *dayCost) {
			d.lost += took
			d.estimated = d.estimated || guess
		})
	}
	out := map[statusKey]Cost{}
	for k, t := range tests {
		out[k] = Cost{len(t.in), int64(math.Round(t.lost)), t.estimated}
	}
	return out, days
}

// repeatWithin is how long after a build somebody may still repeat it.
const repeatWithin = 7 * dayMS

// UpdateCosts works out what tests cost in the window. It goes by the causes
// that scoring stored, so it runs after Rescore or RescoreRuns. Unless runIDs
// is empty, it is only for the repositories of these runs.
func (s *Store) UpdateCosts(ctx context.Context, now time.Time, window time.Duration, runIDs []int64) error {
	// Whole days, so that the days add up to the same as the tests.
	from := dayOf(now.Add(-window).UnixMilli())
	var repos repoFilter
	if len(runIDs) > 0 {
		in, list, err := among(s.db.postgres, runIDs)
		if err != nil {
			return err
		}
		repos = repoFilter{` IN (SELECT s2.repo_id FROM runs r2 JOIN suites s2 ON s2.id = r2.suite_id WHERE r2.id ` + in + `)`, []any{list}}
	}
	runs, first, err := s.costRuns(ctx, from-repeatWithin, now.Add(clockSkew).UnixMilli(), repos)
	if err != nil {
		return err
	}
	failures, err := s.costFailures(ctx, first)
	if err != nil {
		return err
	}
	c := newCosts(runs, failures)
	if c.passed, err = s.outcomes(ctx, c.unclear()); err != nil {
		return err
	}
	builds := c.builds()
	repeats := c.repeats(builds)
	estimated, err := s.testTimes(ctx, runs, repeats)
	if err != nil {
		return err
	}
	costs, days := c.add(builds, repeats, estimated, from)
	if err := s.writeTestCosts(ctx, costs, repos); err != nil {
		return err
	}
	if err := s.writeCostDays(ctx, days, from, repos); err != nil {
		return err
	}
	return s.countFlaky(ctx, now, repos)
}

// countFlaky stores the number of FLAKY tests of each suite, and of each
// repository with suite 0, for today. A test that is FLAKY in several variants
// counts once. The first count of a day is for all repositories, because
// their sum would be too low without the ones that had no upload yet.
func (s *Store) countFlaky(ctx context.Context, now time.Time, repos repoFilter) error {
	last, err := s.LastRun(ctx, flakyCounted)
	if err != nil {
		return err
	}
	today := dayOf(now.UnixMilli())
	all := len(repos.args) == 0
	if last.UnixMilli() < today {
		all, repos = true, repoFilter{}
	}
	if _, err := s.exec(ctx, `WITH n AS (
			SELECT su.repo_id, su.id AS suite_id, COUNT(DISTINCT CASE WHEN ts.state = 'FLAKY' THEN ts.test_id END) AS flaky
			FROM test_status ts JOIN tests t ON t.id = ts.test_id JOIN suites su ON su.id = t.suite_id
			WHERE 1 = 1`+repos.on("su.repo_id")+` GROUP BY su.repo_id, su.id)
		INSERT INTO cost_days (repo_id, suite_id, day, builds, builds_broken, lost_ms, lost_estimated, flaky_tests)
		SELECT repo_id, suite_id, CAST(? AS BIGINT), 0, 0, 0, FALSE, flaky FROM n
		UNION ALL SELECT repo_id, 0, CAST(? AS BIGINT), 0, 0, 0, FALSE, SUM(flaky) FROM n GROUP BY repo_id
		ON CONFLICT (repo_id, suite_id, day) DO UPDATE SET flaky_tests = excluded.flaky_tests
			WHERE cost_days.flaky_tests IS DISTINCT FROM excluded.flaky_tests`, append(slices.Clone(repos.args), today, today)...); err != nil {
		return fmt.Errorf("store: count flaky tests: %w", err)
	}
	if !all {
		return nil
	}
	return s.SetLastRun(ctx, flakyCounted, now)
}

// repoFilter limits a query to some repositories, or to none if it is empty.
type repoFilter struct {
	in   string
	args []any
}

func (f repoFilter) on(column string) string {
	if f.in == "" {
		return ""
	}
	return " AND " + column + f.in
}

func (s *Store) costRuns(ctx context.Context, from, to int64, repos repoFilter) (map[int64]costRun, int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ru.id, su.repo_id, ru.suite_id, ru.ci_run_id, ru.ci_attempt, ru.variant,
			ru.infra_excluded, ru.cancelled, ru.started_at, ru.duration_ms, ru.sha
		FROM runs ru JOIN suites su ON su.id = ru.suite_id
		WHERE ru.started_at >= ? AND ru.started_at <= ?`+repos.on("su.repo_id"), append([]any{from, to}, repos.args...)...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: runs with a cost: %w", err)
	}
	defer rows.Close()
	runs, first := map[int64]costRun{}, int64(math.MaxInt64)
	for rows.Next() {
		var (
			r                costRun
			infra, cancelled bool
			sha              string
		)
		if err := rows.Scan(&r.id, &r.repo, &r.suite, &r.ci, &r.attempt, &r.variant, &infra, &cancelled, &r.started, &r.duration, &sha); err != nil {
			return nil, 0, fmt.Errorf("store: scan run with a cost: %w", err)
		}
		if r.ci == "" && sha != "" {
			r.ci, r.attempt = "commit "+sha, 0
		}
		r.void = infra || cancelled
		runs[r.id], first = r, min(first, r.id)
	}
	return runs, first, rows.Err()
}

func (s *Store) costFailures(ctx context.Context, first int64) ([]costFailure, error) {
	// See writeCauses for the plus.
	rows, err := s.db.QueryContext(ctx, `SELECT r.run_id, r.test_id, t.key, r.variant, r.outcome, r.muted, r.cause, r.attempts, r.failed_attempts, r.duration_ms
		FROM results r JOIN tests t ON t.id = r.test_id WHERE r.failed_attempts > 0 AND +r.run_id >= ?`, first)
	if err != nil {
		return nil, fmt.Errorf("store: failures with a cost: %w", err)
	}
	defer rows.Close()
	var out []costFailure
	for rows.Next() {
		var (
			f                          costFailure
			outcome                    string
			attempts, failed, duration int64
		)
		if err := rows.Scan(&f.run, &f.testID, &f.key, &f.variant, &outcome, &f.muted, &f.cause, &attempts, &failed, &duration); err != nil {
			return nil, fmt.Errorf("store: scan failure with a cost: %w", err)
		}
		f.red = outcome == "failed"
		f.lost = float64(duration) * float64(failed) / float64(max(attempts, failed))
		out = append(out, f)
	}
	return out, rows.Err()
}

// outcomes tells whether tests passed in runs, given in pairs. Skipped tests
// are left out.
func (s *Store) outcomes(ctx context.Context, pairs [][2]int64) (map[resultKey]bool, error) {
	out := map[resultKey]bool{}
	for batch := range slices.Chunk(pairs, statusBatch) {
		if err := s.addOutcomes(ctx, out, batch); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) addOutcomes(ctx context.Context, out map[resultKey]bool, pairs [][2]int64) error {
	var (
		from string
		args []any
	)
	if s.db.postgres {
		var runs, tests []int64
		for _, p := range pairs {
			runs, tests = append(runs, p[0]), append(tests, p[1])
		}
		from, args = `unnest(?::bigint[], ?::bigint[]) AS p(run_id, test_id) JOIN results r ON r.run_id = p.run_id AND r.test_id = p.test_id`, []any{runs, tests}
	} else {
		list, err := json.Marshal(pairs)
		if err != nil {
			return fmt.Errorf("store: outcomes: %w", err)
		}
		// CROSS JOIN makes SQLite start with the pairs.
		from, args = `json_each(?) p CROSS JOIN results r ON r.run_id = json_extract(p.value, '$[0]') AND r.test_id = json_extract(p.value, '$[1]')`, []any{string(list)}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.run_id, r.test_id, r.variant, r.outcome FROM `+from+` WHERE r.outcome <> 'skipped'`, args...)
	if err != nil {
		return fmt.Errorf("store: outcomes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k       resultKey
			outcome string
		)
		if err := rows.Scan(&k.run, &k.testID, &k.variant, &outcome); err != nil {
			return fmt.Errorf("store: scan outcome: %w", err)
		}
		out[k] = outcome == "passed"
	}
	return rows.Err()
}

// testTimes adds up the test times of the repeated runs that nobody measured.
func (s *Store) testTimes(ctx context.Context, runs map[int64]costRun, repeats map[int64][]statusKey) (map[int64]int64, error) {
	unmeasured := map[int64]bool{}
	for id := range repeats {
		if runs[id].duration == 0 {
			unmeasured[id] = true
		}
	}
	out := map[int64]int64{}
	for _, id := range sortedKeys(unmeasured) {
		ms, err := s.testTime(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = ms
	}
	return out, nil
}

// testTime adds up the times of the tests in a run, each Go subtest once.
func (s *Store) testTime(ctx context.Context, runID int64) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.key, r.variant, r.duration_ms FROM results r JOIN tests t ON t.id = r.test_id
		WHERE r.run_id = ? AND r.duration_ms > 0`, runID)
	if err != nil {
		return 0, fmt.Errorf("store: test times: %w", err)
	}
	defer rows.Close()
	type test struct{ key, variant string }
	times, parents := map[test]int64{}, map[test]bool{}
	for rows.Next() {
		var (
			t  test
			ms int64
		)
		if err := rows.Scan(&t.key, &t.variant, &ms); err != nil {
			return 0, fmt.Errorf("store: scan test time: %w", err)
		}
		times[t] = ms
		for key := range parentKeys(t.key) {
			parents[test{key, t.variant}] = true
		}
	}
	var sum int64
	for t, ms := range times {
		if !parents[t] {
			sum += ms
		}
	}
	return sum, rows.Err()
}

// writeTestCosts stores the costs that changed. Tests that are not in costs
// cost nothing any more.
func (s *Store) writeTestCosts(ctx context.Context, costs map[statusKey]Cost, repos repoFilter) error {
	rows, err := s.db.QueryContext(ctx, `SELECT ts.test_id, ts.variant, ts.builds_broken, ts.lost_ms, ts.lost_estimated
		FROM test_status ts JOIN tests t ON t.id = ts.test_id JOIN suites su ON su.id = t.suite_id
		WHERE (ts.builds_broken > 0 OR ts.lost_ms > 0)`+repos.on("su.repo_id"), repos.args...)
	if err != nil {
		return fmt.Errorf("store: stored costs: %w", err)
	}
	defer rows.Close()
	type change struct {
		statusKey
		Cost
	}
	var changes []change
	stored := map[statusKey]Cost{}
	for rows.Next() {
		var (
			k   statusKey
			old Cost
		)
		if err := rows.Scan(&k.testID, &k.variant, &old.BuildsBroken, &old.LostMS, &old.LostEstimated); err != nil {
			return fmt.Errorf("store: scan stored cost: %w", err)
		}
		stored[k] = old
		if _, ok := costs[k]; !ok {
			changes = append(changes, change{k, Cost{}})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: stored costs: %w", err)
	}
	for k, c := range costs {
		if c != stored[k] {
			changes = append(changes, change{k, c})
		}
	}
	slices.SortFunc(changes, func(a, b change) int {
		return cmp.Or(cmp.Compare(a.testID, b.testID), cmp.Compare(a.variant, b.variant))
	})
	for batch := range slices.Chunk(changes, statusBatch) {
		err := s.tx(ctx, func(tx *transaction) error {
			stmt := `UPDATE test_status SET builds_broken = ?, lost_ms = ?, lost_estimated = ? WHERE test_id = ? AND variant = ?`
			for _, c := range batch {
				if _, err := tx.ExecContext(ctx, stmt, c.BuildsBroken, c.LostMS, c.LostEstimated, c.testID, c.variant); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("store: write costs: %w", err)
		}
	}
	return nil
}

// writeCostDays replaces the days from the time from on. A day whose runs may
// be deleted never gets smaller.
func (s *Store) writeCostDays(ctx context.Context, days map[costDay]dayCost, from int64, repos repoFilter) error {
	deleted, err := s.LastRun(ctx, deletedBefore)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT d.repo_id, d.suite_id, d.day, d.builds, d.builds_broken, d.lost_ms, d.lost_estimated
		FROM cost_days d WHERE d.day >= ?`+repos.on("d.repo_id"), append([]any{from}, repos.args...)...)
	if err != nil {
		return fmt.Errorf("store: stored days: %w", err)
	}
	defer rows.Close()
	stored := map[costDay]CostSummary{}
	for rows.Next() {
		var (
			k costDay
			c CostSummary
		)
		if err := rows.Scan(&k.repo, &k.suite, &k.day, &c.Builds, &c.BuildsBroken, &c.LostMS, &c.LostEstimated); err != nil {
			return fmt.Errorf("store: scan stored day: %w", err)
		}
		stored[k] = c
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: stored days: %w", err)
	}
	next := map[costDay]CostSummary{}
	for k, d := range days {
		next[k] = CostSummary{d.builds, Cost{d.broken, int64(math.Round(d.lost)), d.estimated}}
	}
	changes := map[costDay]CostSummary{}
	for k, old := range stored {
		c := next[k]
		if k.day < deleted.UnixMilli() {
			c = CostSummary{max(c.Builds, old.Builds), Cost{max(c.BuildsBroken, old.BuildsBroken), max(c.LostMS, old.LostMS), c.LostEstimated || old.LostEstimated}}
		}
		if c != old {
			changes[k] = c
		}
	}
	for k, c := range next {
		if _, ok := stored[k]; !ok {
			changes[k] = c
		}
	}
	keys := slices.SortedFunc(maps.Keys(changes), func(a, b costDay) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.suite, b.suite), cmp.Compare(a.day, b.day))
	})
	for batch := range slices.Chunk(keys, statusBatch) {
		err := s.tx(ctx, func(tx *transaction) error {
			for _, k := range batch {
				c := changes[k]
				if _, err := tx.ExecContext(ctx, `INSERT INTO cost_days (repo_id, suite_id, day, builds, builds_broken, lost_ms, lost_estimated)
					VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (repo_id, suite_id, day) DO UPDATE SET builds = excluded.builds,
						builds_broken = excluded.builds_broken, lost_ms = excluded.lost_ms, lost_estimated = excluded.lost_estimated`,
					k.repo, k.suite, k.day, c.Builds, c.BuildsBroken, c.LostMS, c.LostEstimated); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("store: write days: %w", err)
		}
	}
	return nil
}

// CostSummary is what flaky tests cost over some days.
type CostSummary struct {
	Builds int `json:"builds"`
	Cost
}

func sortedKeys(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
