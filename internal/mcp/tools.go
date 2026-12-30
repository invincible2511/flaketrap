package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/invincible2511/flaketrap/internal/repro"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

// Answers go into the context of a language model, where every byte costs
// money and attention.
const (
	defaultLimit = 20
	maxLimit     = 100
	maxFailures  = 30
	maxHistory   = 20
	maxRuns      = 20
	shortMessage = 1000
	longMessage  = 4000
)

type tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]bool `json:"annotations"`

	call func(*Server, context.Context, json.RawMessage) (any, error)
}

var readOnly = map[string]bool{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}

const (
	repoSchema  = `"repo":{"type":"string","description":"Repository as owner/name. Leave out for all."}`
	suiteSchema = `"suite":{"type":"string","description":"Suite name. Leave out for all."}`
)

var toolList = []tool{
	{
		Name:  "check_failures",
		Title: "Are the failures of a CI run flaky?",
		Description: "Lists the tests that failed in CI for a pull request, a commit, a branch or one run, and says for each if it is known to be flaky or if the change probably broke it. " +
			"For a pull request or branch it looks at the newest commit that has results. Give exactly one of pr, sha, branch and run_id.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"pr":{"type":"integer","minimum":1,"description":"Pull request number. Needs repo if the server has several repositories."},` +
			`"sha":{"type":"string","pattern":"^[0-9a-fA-F]{7,64}$","description":"Commit, at least the first 7 characters"},` +
			`"branch":{"type":"string","description":"Branch name"},` +
			`"run_id":{"type":"integer","minimum":1,"description":"Run number of flaketrap, not of the CI"},` + repoSchema + `,` + suiteSchema + `}}`),
		call: with((*Server).checkFailures),
	},
	{
		Name:  "list_flaky_tests",
		Title: "List flaky tests",
		Description: "Lists tests by state, those that broke the most builds first. Default: the FLAKY and BROKEN ones. " +
			"Use search to find a test by a part of its name, its file or an error message; with search and without states it looks at all states.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"search":{"type":"string","maxLength":200,"description":"Words that must all be in the name, the file or a recent error, for example TestLock or timeout"},` +
			`"states":{"type":"array","items":{"type":"string","enum":["FLAKY","BROKEN","HEALTHY","NEW","INACTIVE"]},"description":"NEW means too few runs to say"},` +
			`"owner":{"type":"string","description":"Only tests of this owner, for example @acme/payments, or none for tests without an owner"},` +
			`"quarantined":{"type":"boolean","description":"Only tests that are in quarantine, or only those that are not"},` +
			`"error_id":{"type":"string","description":"Only tests that failed with this error of list_shared_errors"},` +
			`"sort":{"type":"string","enum":["builds","time","score","since","name"],"description":"builds broken (default), time lost, score, last change of state, or name"},` +
			`"limit":{"type":"integer","minimum":1,"maximum":100,"default":20},` +
			`"offset":{"type":"integer","minimum":0,"default":0},` + repoSchema + `,` + suiteSchema + `}}`),
		call: with((*Server).listTests),
	},
	{
		Name:  "get_test",
		Title: "Get one test",
		Description: "Returns what is needed to fix one test: its state, owner and cost, the recent errors, the recent results, and shell commands that check out the commit of the last failure and run the test until it fails. " +
			"The test_id comes from the other tools.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["test_id"],"properties":{` +
			`"test_id":{"type":"integer","minimum":1}}}`),
		call: with((*Server).getTest),
	},
	{
		Name:        "list_shared_errors",
		Title:       "List errors that many flaky tests share",
		Description: "Lists errors that several flaky tests fail with, those of the most tests first. One fix often repairs all of them. Use list_flaky_tests with error_id to see all tests of one.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"limit":{"type":"integer","minimum":1,"maximum":100,"default":20},` + repoSchema + `,` + suiteSchema + `}}`),
		call: with((*Server).listErrors),
	},
}

func init() {
	for i := range toolList {
		toolList[i].Annotations = readOnly
	}
}

var errNoTool = errors.New("mcp: no such tool")

// badInput is a mistake that the assistant can correct by itself.
type badInput string

func (e badInput) Error() string { return string(e) }

// with decodes the arguments strictly: a misspelled filter would otherwise
// give a wrong answer without a warning.
func with[T any](f func(*Server, context.Context, T) (any, error)) func(*Server, context.Context, json.RawMessage) (any, error) {
	return func(s *Server, ctx context.Context, raw json.RawMessage) (any, error) {
		var args T
		if raw = bytes.TrimSpace(raw); len(raw) > 0 && string(raw) != "null" {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&args); err != nil {
				return nil, badInput("wrong arguments: " + strings.TrimPrefix(err.Error(), "json: "))
			}
			if _, err := dec.Token(); !errors.Is(err, io.EOF) {
				return nil, badInput("wrong arguments: want one object")
			}
		}
		return f(s, ctx, args)
	}
}

// call runs a tool. An error is for the log; what the assistant can act on is
// in text, with isError set.
func (s *Server) call(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error) {
	i := slices.IndexFunc(toolList, func(t tool) bool { return t.Name == name })
	if i < 0 {
		return "", false, errNoTool
	}
	if s.Refresh != nil {
		if err := s.Refresh(ctx); ctx.Err() != nil {
			return "flaketrap is still working out which tests are flaky; try again in a minute", true, nil
		} else if err != nil {
			return "", false, err
		}
	}
	v, err := toolList[i].call(s, ctx, args)
	var bad badInput
	switch {
	case errors.As(err, &bad):
		return string(bad), true, nil
	case store.IsBusy(err), errors.Is(err, context.DeadlineExceeded):
		return "flaketrap is busy; try again in a few seconds", true, nil
	case err != nil:
		return "", false, err
	}
	return string(encode(v)), false, nil
}

type listArgs struct {
	Repo        string   `json:"repo"`
	Suite       string   `json:"suite"`
	Search      string   `json:"search"`
	States      []string `json:"states"`
	Owner       string   `json:"owner"`
	Quarantined *bool    `json:"quarantined"`
	ErrorID     string   `json:"error_id"`
	Sort        string   `json:"sort"`
	Limit       int      `json:"limit"`
	Offset      int      `json:"offset"`
}

type testRow struct {
	TestID       int64       `json:"test_id"`
	Repo         string      `json:"repo,omitempty"`
	Suite        string      `json:"suite"`
	Key          string      `json:"key"`
	File         string      `json:"file,omitempty"`
	Variant      string      `json:"variant,omitempty"`
	Owner        string      `json:"owner,omitempty"`
	State        score.State `json:"state"`
	Since        string      `json:"since"`
	Runs         int         `json:"runs"`
	RedRuns      int         `json:"red_runs"`
	BuildsBroken int         `json:"builds_broken"`
	TimeLost     string      `json:"time_lost,omitempty"`
	Quarantine   string      `json:"quarantine,omitempty"`
	LastError    string      `json:"last_error,omitempty"`
}

type testList struct {
	Tests []testRow `json:"tests"`
	// NextOffset is set when there are more.
	NextOffset int `json:"next_offset,omitempty"`
}

const (
	maxSearch      = 200
	maxSearchWords = 10
	maxText        = 1000
)

func limitOf(n int) (int, error) {
	if n < 0 || n > maxLimit {
		return 0, badInput(fmt.Sprintf("limit must be between 1 and %d", maxLimit))
	}
	return cmp.Or(n, defaultLimit), nil
}

func (s *Server) listTests(ctx context.Context, a listArgs) (any, error) {
	limit, err := limitOf(a.Limit)
	if err != nil {
		return nil, err
	}
	f := store.Filter{Repo: a.Repo, Suite: a.Suite, Search: a.Search, Owner: strings.TrimSpace(a.Owner), Quarantined: a.Quarantined,
		Error: a.ErrorID, Sort: store.Sort(a.Sort), Limit: limit + 1, Offset: a.Offset}
	switch {
	case utf8.RuneCountInString(a.Search) > maxSearch, len(strings.Fields(a.Search)) > maxSearchWords:
		return nil, badInput(fmt.Sprintf("search for at most %d words and %d characters", maxSearchWords, maxSearch))
	case len(f.Owner) > maxText:
		return nil, badInput("the owner is too long")
	case a.ErrorID != "" && !store.ValidErrorID(a.ErrorID):
		return nil, badInput("error_id must be the id of an error of list_shared_errors")
	case a.Sort != "" && !f.Sort.Valid():
		return nil, badInput("sort must be builds, time, score, since or name")
	case a.Offset < 0:
		return nil, badInput("offset must be 0 or more")
	}
	if strings.EqualFold(f.Owner, store.NoOwner) {
		f.Owner = store.NoOwner
	}
	for _, v := range a.States {
		st := score.State(strings.ToUpper(v))
		if !slices.Contains([]score.State{score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive}, st) {
			return nil, badInput("states can be FLAKY, BROKEN, HEALTHY, NEW and INACTIVE")
		}
		f.States = append(f.States, st)
	}
	if len(f.States) == 0 && strings.TrimSpace(a.Search) == "" {
		f.States = []score.State{score.Flaky, score.Broken}
	}
	if a.Search != "" && s.StartSearch != nil {
		done, ok := s.StartSearch(ctx)
		if !ok {
			return nil, badInput("too many searches at the same time; try again in a few seconds")
		}
		defer done()
	}
	if f, err = s.Store.FindErrors(ctx, f); err != nil {
		return nil, err
	}
	rows, err := s.Store.Statuses(ctx, f, s.Now())
	if err != nil {
		return nil, err
	}
	out := testList{Tests: []testRow{}}
	if len(rows) > limit {
		rows, out.NextOffset = rows[:limit], a.Offset+limit
	}
	for _, r := range rows {
		t := row(r)
		t.LastError = shorten(firstLine(r.LastFailure), 300)
		out.Tests = append(out.Tests, t)
	}
	return out, nil
}

func row(r store.TestStatus) testRow {
	t := testRow{TestID: r.TestID, Repo: r.Repo, Suite: r.Suite, Key: r.Key, File: r.File, Variant: r.Variant, Owner: r.Owner,
		State: r.State, Since: day(r.Since), Runs: r.Runs, RedRuns: r.RedRuns, Quarantine: r.Quarantine}
	if r.Cost != nil {
		t.BuildsBroken, t.TimeLost = r.BuildsBroken, r.Lost()
	}
	return t
}

type testArgs struct {
	TestID int64 `json:"test_id"`
}

type testDetail struct {
	TestID     int64           `json:"test_id"`
	URL        string          `json:"url,omitempty"`
	Repo       string          `json:"repo,omitempty"`
	Suite      string          `json:"suite"`
	Key        string          `json:"key"`
	File       string          `json:"file,omitempty"`
	Owner      string          `json:"owner,omitempty"`
	FirstSeen  string          `json:"first_seen"`
	Quarantine *quarantineInfo `json:"quarantine,omitempty"`
	Statuses   []variantStatus `json:"statuses"`
	Errors     []recentError   `json:"recent_errors"`
	Results    []result        `json:"recent_results"`
	Reproduce  *repro.Plan     `json:"reproduce,omitempty"`
}

type quarantineInfo struct {
	Mode    string `json:"mode"`
	Reason  string `json:"reason,omitempty"`
	Expires string `json:"expires,omitempty"`
}

type variantStatus struct {
	Variant      string      `json:"variant,omitempty"`
	State        score.State `json:"state"`
	Since        string      `json:"since"`
	Runs         int         `json:"runs"`
	RedRuns      int         `json:"red_runs"`
	MixedCommits int         `json:"commits_with_pass_and_fail"`
	BuildsBroken int         `json:"builds_broken"`
	TimeLost     string      `json:"time_lost,omitempty"`
}

type recentError struct {
	At      string `json:"at"`
	RunID   int64  `json:"run_id,omitempty"`
	Message string `json:"message"`
	// Known means that the test failed with it before for no reason in the
	// code.
	Known      bool   `json:"known_flaky_error"`
	ErrorID    string `json:"error_id,omitempty"`
	OtherTests int    `json:"other_tests_with_this_error,omitempty"`
}

type result struct {
	RunID      int64  `json:"run_id"`
	At         string `json:"at"`
	SHA        string `json:"sha,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PR         int    `json:"pr,omitempty"`
	Variant    string `json:"variant,omitempty"`
	Outcome    string `json:"outcome"`
	Failed     int    `json:"failed_attempts,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

func (s *Server) getTest(ctx context.Context, a testArgs) (any, error) {
	if a.TestID <= 0 {
		return nil, badInput("test_id is missing; list_flaky_tests with search finds it")
	}
	d, err := s.Store.Test(ctx, a.TestID, 100, s.Now())
	if errors.Is(err, store.ErrNotFound) {
		return nil, badInput(fmt.Sprintf("there is no test %d; list_flaky_tests with search finds the right test_id", a.TestID))
	}
	if err != nil {
		return nil, err
	}
	out := testDetail{TestID: d.ID, URL: s.url("tests", d.ID), Repo: d.Repo, Suite: d.Suite, Key: d.Key, File: d.File, Owner: d.Owner, FirstSeen: day(d.FirstSeen),
		Statuses: []variantStatus{}, Errors: []recentError{}, Results: []result{}, Reproduce: repro.For(d)}
	if q := d.Quarantine; q != nil {
		out.Quarantine = &quarantineInfo{Mode: q.Mode, Reason: shorten(q.Reason, shortMessage), Expires: day(q.ExpiresAt)}
	}
	for _, r := range d.Statuses {
		v := variantStatus{Variant: r.Variant, State: r.State, Since: day(r.Since), Runs: r.Runs, RedRuns: r.RedRuns, MixedCommits: r.MixedCommits}
		if r.Cost != nil {
			v.BuildsBroken, v.TimeLost = r.BuildsBroken, r.Lost()
		}
		out.Statuses = append(out.Statuses, v)
	}
	seen := map[string]bool{}
	for _, f := range d.Samples {
		if seen[f.Message] {
			continue
		}
		seen[f.Message] = true
		out.Errors = append(out.Errors, recentError{At: minute(f.CreatedAt), RunID: f.RunID, Message: shorten(f.Message, longMessage), Known: f.Explained,
			ErrorID: f.ErrorID, OtherTests: f.OtherTests})
	}
	for _, h := range d.History[:min(len(d.History), maxHistory)] {
		out.Results = append(out.Results, result{RunID: h.RunID, At: minute(h.StartedAt), SHA: short(h.SHA), Branch: h.Branch, PR: h.PR, Variant: h.Variant,
			Outcome: h.Outcome, Failed: h.FailedAttempts, DurationMS: h.DurationMS})
	}
	return out, nil
}

type errorArgs struct {
	Repo  string `json:"repo"`
	Suite string `json:"suite"`
	Limit int    `json:"limit"`
}

type sharedError struct {
	ErrorID  string               `json:"error_id"`
	Tests    int                  `json:"tests"`
	LastSeen string               `json:"last_seen"`
	Message  string               `json:"message"`
	Examples []store.ErrorExample `json:"examples"`
}

func (s *Server) listErrors(ctx context.Context, a errorArgs) (any, error) {
	limit, err := limitOf(a.Limit)
	if err != nil {
		return nil, err
	}
	list, err := s.Store.SharedErrors(ctx, a.Repo, a.Suite, limit)
	if err != nil {
		return nil, err
	}
	out := []sharedError{}
	for _, e := range list {
		out = append(out, sharedError{ErrorID: e.ID, Tests: e.Tests, LastSeen: minute(e.LastSeen), Message: shorten(e.Message, shortMessage), Examples: e.Examples})
	}
	return map[string]any{"errors": out}, nil
}

type checkArgs struct {
	PR     int    `json:"pr"`
	SHA    string `json:"sha"`
	Branch string `json:"branch"`
	RunID  int64  `json:"run_id"`
	Repo   string `json:"repo"`
	Suite  string `json:"suite"`
}

type checkResult struct {
	Commit string `json:"commit,omitempty"`
	PR     int    `json:"pr,omitempty"`
	Repo   string `json:"repo,omitempty"`
	// Runs counts the uploads that were looked at.
	Runs     int             `json:"runs_checked"`
	Failures []failedTest    `json:"failures"`
	Counts   map[Verdict]int `json:"tests_by_verdict"`
	// Retried counts tests that failed first and then passed.
	Retried int    `json:"passed_after_retry,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Verdict says what a failure most likely is.
type Verdict string

const (
	// KnownFlaky is a FLAKY test with an error that comes and goes without a
	// change in the code.
	KnownFlaky Verdict = "known_flaky"
	// NewError is a FLAKY test with an error it never had.
	NewError Verdict = "flaky_test_but_new_error"
	// Broken failed with this error on a protected branch before the change.
	Broken Verdict = "broken_before_this_change"
	// BrokenNewError was broken before the change too, but with other errors.
	BrokenNewError Verdict = "broken_test_but_new_error"
	// Accepted is an error that nothing shows to be flaky, but quarantine
	// covers it: a person accepted it.
	Accepted Verdict = "accepted_by_quarantine"
	// SeenBefore is a test that is not FLAKY, but this error came and went
	// without a change in the code, maybe on this very commit.
	SeenBefore Verdict = "error_came_and_went"
	// Unknown has no history that would excuse it.
	Unknown Verdict = "probably_caused_by_this_change"
)

type failedTest struct {
	TestID     int64   `json:"test_id"`
	RunID      int64   `json:"run_id"`
	URL        string  `json:"url,omitempty"`
	Suite      string  `json:"suite"`
	Key        string  `json:"key"`
	File       string  `json:"file,omitempty"`
	Variant    string  `json:"variant,omitempty"`
	Owner      string  `json:"owner,omitempty"`
	Verdict    Verdict `json:"verdict"`
	FailedRuns int     `json:"failed_in_runs"`
	Quarantine string  `json:"quarantine,omitempty"`
	Message    string  `json:"message,omitempty"`
}

// verdict judges a failure. onProtected says that a protected branch had the
// same error before.
func verdict(t store.RunTest, onProtected bool) Verdict {
	switch {
	case t.Explained && t.State == score.Flaky:
		return KnownFlaky
	case t.Explained:
		return SeenBefore
	case t.BrokenBefore && onProtected:
		return Broken
	case t.BrokenBefore:
		return BrokenNewError
	case t.Known && t.Muted():
		return Accepted
	case t.State == score.Flaky:
		return NewError
	}
	return Unknown
}

// newest returns the run of the newest commit. Runs come in the order they
// started, and somebody can run the jobs of an old commit again.
func newest(runs []store.RunInfo) store.RunInfo {
	best := runs[0]
	for _, r := range runs[1:] {
		if !best.CommitTime.IsZero() && r.CommitTime.After(best.CommitTime) {
			best = r
		}
	}
	return best
}

func (s *Server) checkFailures(ctx context.Context, a checkArgs) (any, error) {
	given := 0
	for _, set := range []bool{a.PR != 0, a.SHA != "", a.Branch != "", a.RunID != 0} {
		if set {
			given++
		}
	}
	switch {
	case given != 1:
		return nil, badInput("give exactly one of pr, sha, branch and run_id")
	case a.PR < 0, a.RunID < 0:
		return nil, badInput("pr and run_id must be positive")
	case a.SHA != "" && !store.ValidSHAPrefix(a.SHA):
		return nil, badInput("sha must be 7 to 64 hexadecimal characters")
	}
	protected := s.Protected
	if protected == nil {
		protected = store.ProtectedBranches([]string{"main", "master"})
	}
	var ids []int64
	out := checkResult{Failures: []failedTest{}, Counts: map[Verdict]int{}}
	if a.RunID != 0 {
		ids = []int64{a.RunID}
	} else {
		runs, err := s.Store.Runs(ctx, store.RunFilter{Repo: a.Repo, Suite: a.Suite, PR: a.PR, SHA: a.SHA, Branch: a.Branch,
			NoPR: a.Branch != "" && protected(a.Branch, 0), Limit: 200})
		if err != nil {
			return nil, err
		}
		if len(runs) == 0 {
			return nil, badInput("flaketrap has no results for this; the upload may still be on its way, or the name is different")
		}
		for _, r := range runs {
			if r.Repo != runs[0].Repo {
				return nil, badInput("several repositories match; give repo as well, for example " + runs[0].Repo + " or " + r.Repo)
			}
		}
		last, left := newest(runs), 0
		var others []int
		for _, r := range runs {
			switch {
			case r.SHA != last.SHA:
				if a.Branch != "" && r.PR != 0 && r.PR != last.PR && !slices.Contains(others, r.PR) {
					others = append(others, r.PR)
				}
			case len(ids) == maxRuns:
				left++
			default:
				ids = append(ids, r.ID)
			}
		}
		if len(others) > 0 {
			out.Note = fmt.Sprintf("Other pull requests come from a branch with this name too, such as %d. Give pr to check one of them.", others[0])
		}
		if left > 0 {
			out.Note = strings.TrimSpace(out.Note + " " + fmt.Sprintf("Only the newest %d uploads of this commit were checked; %d are left out. Give suite to see others.", maxRuns, left))
		}
	}
	pending, err := s.Store.AnyPending(ctx, ids...)
	if err != nil {
		return nil, err
	}
	if pending {
		out.Note = strings.TrimSpace(out.Note + " Some results are not scored yet, so a verdict can change within a minute.")
	}

	type key struct {
		id      int64
		variant string
	}
	index := map[key]int{}
	retried := map[key]bool{}
	excluded := false
	for _, id := range ids {
		sum, err := s.Store.RunSummary(ctx, id, s.Now())
		if errors.Is(err, store.ErrNotFound) {
			return nil, badInput(fmt.Sprintf("there is no run %d", id))
		}
		if err != nil {
			return nil, err
		}
		out.Runs++
		out.Commit, out.Repo, out.PR = cmp.Or(out.Commit, sum.Run.SHA), sum.Run.Repo, cmp.Or(out.PR, sum.Run.PR)
		excluded = excluded || sum.Run.InfraExcluded
		onProtected, err := s.Store.SeenOnProtected(ctx, sum, protected)
		if err != nil {
			return nil, err
		}
		for i, t := range sum.Tests {
			k := key{t.TestID, t.Variant}
			if t.Outcome != "failed" {
				retried[k] = true
				continue
			}
			v := verdict(t, onProtected[i])
			if i, ok := index[k]; ok {
				out.Failures[i].FailedRuns++
				// One failure that the history does not excuse is enough.
				if worse(v, out.Failures[i].Verdict) {
					out.Failures[i].Verdict, out.Failures[i].RunID, out.Failures[i].Message = v, id, shorten(t.Message, shortMessage)
				}
				continue
			}
			index[k] = len(out.Failures)
			out.Failures = append(out.Failures, failedTest{TestID: t.TestID, RunID: id, URL: s.url("tests", t.TestID), Suite: sum.Run.Suite, Key: t.Key, File: t.File,
				Variant: t.Variant, Owner: t.Owner, Verdict: v, FailedRuns: 1, Quarantine: t.Quarantined, Message: shorten(t.Message, shortMessage)})
		}
	}
	for k := range retried {
		if _, failed := index[k]; !failed {
			out.Retried++
		}
	}
	for _, f := range out.Failures {
		out.Counts[f.Verdict]++
	}
	if excluded {
		out.Note = strings.TrimSpace(out.Note + " Most tests of a run failed at once, which points to the machine or the setup.")
	}
	slices.SortStableFunc(out.Failures, func(x, y failedTest) int {
		return cmp.Compare(slices.Index(severity, x.Verdict), slices.Index(severity, y.Verdict))
	})
	if n := len(out.Failures); n > maxFailures {
		out.Failures = out.Failures[:maxFailures]
		out.Note = strings.TrimSpace(fmt.Sprintf("%s Shows %d of %d failed tests, those that need a look first.", out.Note, maxFailures, n))
	}
	return out, nil
}

// severity starts with what needs a look first.
var severity = []Verdict{Unknown, NewError, BrokenNewError, Accepted, SeenBefore, Broken, KnownFlaky}

func worse(a, b Verdict) bool { return slices.Index(severity, a) < slices.Index(severity, b) }

func (s *Server) url(kind string, id int64) string {
	if s.BaseURL == "" {
		return ""
	}
	return fmt.Sprintf("%s/%s/%d", strings.TrimRight(s.BaseURL, "/"), kind, id)
}

func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func minute(t time.Time) string { return t.UTC().Format("2006-01-02T15:04Z") }

func short(sha string) string { return sha[:min(len(sha), 12)] }

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// shorten keeps the start and the end of a long text, because runners put
// what went wrong in either.
func shorten(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head, tail := limit*2/3, len(s)-limit/3
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n[%d bytes left out]\n%s", s[:head], tail-head, s[tail:])
}
