package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	pageSize       = 100
	maxSearch      = 200
	maxSearchWords = 10
	maxOwnerFilter = 1000

	maxParallelSearches = 2

	busySearching = "too many searches at the same time; try again"
)

func parseStates(v string) ([]score.State, error) {
	var out []score.State
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch st := score.State(strings.ToUpper(p)); st {
		case score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive:
			out = append(out, st)
		case "ALL":
			return nil, nil
		default:
			return nil, fmt.Errorf("unknown state %q", p)
		}
	}
	return out, nil
}

// parseFilter reads the filter that the list of tests and the API share.
func parseFilter(q url.Values) (store.Filter, error) {
	f := store.Filter{Repo: q.Get("repo"), Suite: q.Get("suite"), Owner: strings.TrimSpace(q.Get("owner")), Search: q.Get("q"), Error: q.Get("error"), Sort: store.Sort(q.Get("sort"))}
	var err error
	if f.States, err = parseStates(q.Get("state")); err != nil {
		return f, err
	}
	if strings.EqualFold(f.Owner, store.NoOwner) {
		f.Owner = store.NoOwner
	}
	if len(f.Owner) > maxOwnerFilter {
		return f, errors.New("the owner is too long")
	}
	if f.Error != "" && !store.ValidErrorID(f.Error) {
		return f, errors.New("error must be the id of a shared error")
	}
	if f.Sort != "" && !f.Sort.Valid() {
		return f, fmt.Errorf("unknown sort %q", f.Sort)
	}
	if utf8.RuneCountInString(f.Search) > maxSearch || len(strings.Fields(f.Search)) > maxSearchWords {
		return f, fmt.Errorf("search for at most %d words and %d characters", maxSearchWords, maxSearch)
	}
	if v := q.Get("quarantined"); v != "" {
		yes, err := strconv.ParseBool(v)
		if err != nil {
			return f, fmt.Errorf("quarantined must be true or false, not %q", v)
		}
		f.Quarantined = &yes
	}
	return f, nil
}

// startSearch waits for its turn if f has a search, because one reads all
// stored errors and can be costly. ok is false if it took too long.
func (s *Server) startSearch(ctx context.Context, f store.Filter) (done func(), ok bool) {
	if f.Search == "" {
		return func() {}, true
	}
	return s.searchTurn(ctx)
}

func (s *Server) searchTurn(ctx context.Context) (done func(), ok bool) {
	ctx, cancel := context.WithTimeout(ctx, s.searchWait)
	defer cancel()
	select {
	case s.searches <- struct{}{}:
		return func() { <-s.searches }, true
	case <-ctx.Done():
		return nil, false
	}
}

// total counts the statuses that f selects in all its states.
func total(counts map[score.State]int, states []score.State) (n int) {
	for st, c := range counts {
		if len(states) == 0 || slices.Contains(states, st) {
			n += c
		}
	}
	return n
}

func (s *Server) listTests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := parseFilter(q)
	if v := q.Get("offset"); err == nil && v != "" {
		if f.Offset, err = strconv.Atoi(v); err != nil || f.Offset < 0 {
			err = fmt.Errorf("offset must be 0 or more, not %q", v)
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if f.Limit, _ = strconv.Atoi(q.Get("limit")); f.Limit <= 0 {
		f.Limit = 500
	}
	f.Limit = min(f.Limit, 5000)
	done, ok := s.startSearch(r.Context(), f)
	if !ok {
		writeBusy(w)
		return
	}
	defer done()
	now := s.cfg.Now()
	if f, err = s.st.FindErrors(r.Context(), f); err != nil {
		s.internalError(w, err)
		return
	}
	rows, err := s.st.Statuses(r.Context(), f, now)
	if err != nil {
		s.internalError(w, err)
		return
	}
	n := f.Offset + len(rows)
	// Counting reads every test, so do it only when there are more pages, or
	// when this one is past the end.
	if len(rows) == f.Limit || len(rows) == 0 && f.Offset > 0 {
		counts, err := s.st.StateCounts(r.Context(), f, now)
		if err != nil {
			s.internalError(w, err)
			return
		}
		n = total(counts, f.States)
	}
	if rows == nil {
		rows = []store.TestStatus{}
	}
	writeJSON(w, http.StatusOK, api.TestList{Tests: rows, Total: n})
}

// scope is the choice of a repository and a suite.
type scope struct {
	Repo, Suite   string
	Repos, Suites []string
	// ManyRepos is also set when one of two repositories has no name.
	ManyRepos bool
}

func (s *Server) scope(ctx context.Context, repo, suite string) (scope, error) {
	c := scope{Repo: repo, Suite: suite}
	all, err := s.st.Suites(ctx)
	if err != nil {
		return c, err
	}
	for _, r := range all {
		c.Repos = append(c.Repos, r.Repo)
		if repo == "" || r.Repo == repo {
			c.Suites = append(c.Suites, r.Suite)
		}
	}
	slices.Sort(c.Repos)
	c.ManyRepos = len(slices.Compact(slices.Clone(c.Repos))) > 1
	c.Repos, c.Suites = options(c.Repos, repo), options(c.Suites, suite)
	return c, nil
}

// options sorts values and adds the chosen one, so that a form never drops it.
func options(values []string, chosen string) []string {
	if chosen != "" {
		values = append(values, chosen)
	}
	slices.Sort(values)
	return slices.DeleteFunc(slices.Compact(values), func(v string) bool { return v == "" })
}

type choice struct{ Value, Name string }

var (
	stateChoices = []choice{{"flaky,broken", "FLAKY and BROKEN"}, {"flaky", "FLAKY"}, {"broken", "BROKEN"}, {"healthy", "HEALTHY"},
		{"new", "NEW"}, {"inactive", "INACTIVE"}, {"all", "all"}}
	sortChoices = []choice{{"builds", "builds broken"}, {"time", "time lost"}, {"score", "score"}, {"since", "last change of state"}, {"name", "name"}}
)

type stateCount struct {
	State score.State
	Count int
	URL   string
}

type leaderboardData struct {
	scope
	Search, State, Owner, Quarantined, Error, Sort string
	StateChoices, SortChoices                      []choice
	// Shared is the error that Error asks for, if tests still fail with it.
	Shared *store.SharedError
	Tests  []store.TestStatus
	Counts []stateCount
	// From and To number the tests of this page, of Total.
	From, To, Total int
	Previous, Next  string
	// Filtered is set when the filters hide some tests of the suite, apart
	// from the state.
	Filtered bool
	Runs     []store.RunInfo
	// Costs are those of the last Days days.
	Costs store.CostSummary
	Days  int
}

// OwnerURL returns the address of this list for one owner.
func (d leaderboardData) OwnerURL(owner string) string {
	d.Owner = owner
	return d.url(d.State, 1)
}

// url returns the address of this list with other values.
func (d leaderboardData) url(state string, page int) string {
	q := url.Values{}
	for k, v := range map[string]string{"repo": d.Repo, "suite": d.Suite, "q": d.Search, "owner": d.Owner, "quarantined": d.Quarantined, "error": d.Error} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if state != stateChoices[0].Value {
		q.Set("state", state)
	}
	if d.Sort != string(store.SortBuilds) {
		q.Set("sort", d.Sort)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	if len(q) == 0 {
		return "/"
	}
	return "/?" + q.Encode()
}

func (s *Server) leaderboard(w http.ResponseWriter, r *http.Request) {
	ctx, now, q := r.Context(), s.cfg.Now(), r.URL.Query()
	q.Set("state", cmp.Or(q.Get("state"), stateChoices[0].Value))
	q.Set("sort", cmp.Or(q.Get("sort"), string(store.SortBuilds)))
	f, bad := parseFilter(q)
	d := leaderboardData{Search: f.Search, State: strings.ToLower(q.Get("state")), Owner: f.Owner, Quarantined: q.Get("quarantined"), Error: f.Error, Sort: string(f.Sort),
		StateChoices: stateChoices, SortChoices: sortChoices, Filtered: f.Search != "" || f.Owner != "" || f.Error != "" || f.Quarantined != nil}
	if f.Quarantined != nil {
		d.Quarantined = strconv.FormatBool(*f.Quarantined)
	}
	var err error
	if d.scope, err = s.scope(ctx, f.Repo, f.Suite); err != nil {
		s.internalError(w, err)
		return
	}
	if bad != nil {
		s.render(w, r, http.StatusBadRequest, "leaderboard", pageData{Title: "Tests", Error: bad.Error(), Data: d})
		return
	}
	if !slices.ContainsFunc(stateChoices, func(c choice) bool { return c.Value == d.State }) {
		d.StateChoices = append(slices.Clone(stateChoices), choice{d.State, strings.ToUpper(d.State)})
	}

	if f.Error != "" {
		e, err := s.st.SharedError(ctx, f.Error)
		if err == nil {
			d.Shared = &e
		} else if !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, err)
			return
		}
	}

	done, ok := s.startSearch(ctx, f)
	if !ok {
		s.render(w, r, http.StatusServiceUnavailable, "leaderboard", pageData{Title: "Tests", Error: busySearching, Data: d})
		return
	}
	defer done()
	if f, err = s.st.FindErrors(ctx, f); err != nil {
		s.internalError(w, err)
		return
	}
	counts, err := s.st.StateCounts(ctx, f, now)
	if err != nil {
		s.internalError(w, err)
		return
	}
	for _, st := range []score.State{score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive} {
		d.Counts = append(d.Counts, stateCount{st, counts[st], d.url(strings.ToLower(string(st)), 1)})
	}
	d.Total = total(counts, f.States)
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(1, min(page, (d.Total+pageSize-1)/pageSize))
	f.Limit, f.Offset = pageSize, (page-1)*pageSize
	if d.Tests, err = s.st.Statuses(ctx, f, now); err != nil {
		s.internalError(w, err)
		return
	}
	d.From, d.To = f.Offset+1, f.Offset+len(d.Tests)
	if page > 1 {
		d.Previous = d.url(d.State, page-1)
	}
	if d.To < d.Total {
		d.Next = d.url(d.State, page+1)
	}

	if d.Runs, err = s.st.Runs(ctx, store.RunFilter{Repo: d.Repo, Suite: d.Suite, Limit: 20}); err != nil {
		s.internalError(w, err)
		return
	}
	d.Days = int(s.cfg.Score.Window / (24 * time.Hour))
	if d.Costs, err = s.st.Costs(ctx, d.Repo, d.Suite, now.Add(-s.cfg.Score.Window)); err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "leaderboard", pageData{Title: "Tests", Data: d})
}
