package server

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

//go:embed templates/*.html static/*
var assets embed.FS

const (
	cookieName = "flaketrap_session"
	// oldCookie held the API token itself in v0.0.1; any response removes it.
	oldCookie  = "flaketrap_token"
	sessionFor = 30 * 24 * time.Hour
)

type ui struct {
	pages map[string]*template.Template
}

var funcs = template.FuncMap{
	"stateClass": func(s score.State) string { return "state-" + strings.ToLower(string(s)) },
	"ago": func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04")
	},
	"short": func(sha string) string {
		if len(sha) > 8 {
			return sha[:8]
		}
		return sha
	},
	"firstLine": func(s string) string {
		s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
		return s
	},
	"pct": func(f float64) string { return fmt.Sprintf("%.2f", f) },
	"cell": func(h store.HistoryEntry) string {
		switch {
		case h.Outcome == "skipped":
			return "cell-skip"
		case h.Outcome == "failed":
			return "cell-fail"
		case h.FailedAttempts > 0:
			return "cell-retry"
		}
		return "cell-pass"
	},
	"reverse": func(h []store.HistoryEntry) []store.HistoryEntry {
		out := make([]store.HistoryEntry, len(h))
		for i, e := range h {
			out[len(h)-1-i] = e
		}
		return out
	},
}

func newUI() (*ui, error) {
	u := &ui{pages: map[string]*template.Template{}}
	for _, page := range []string{"login", "leaderboard", "trends", "test", "run"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/chart.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("server: parse template %s: %w", page, err)
		}
		u.pages[page] = t
	}
	return u, nil
}

func (u *ui) static() http.Handler {
	sub, _ := fs.Sub(assets, "static")
	return http.StripPrefix("/static/", http.FileServerFS(sub))
}

type pageData struct {
	Title    string
	LoggedIn bool
	Admin    bool
	Open     bool
	Error    string
	Data     any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, code int, page string, d pageData) {
	p := principalFrom(r.Context())
	d.LoggedIn, d.Admin, d.Open = p.token.ID != 0, p.isAdmin(), p.open
	var buf bytes.Buffer
	if err := s.ui.pages[page].Execute(&buf, d); err != nil {
		s.log.Error("render page", "page", page, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// authUI admits requests with a live session, or every request when OpenUI
// is set. A session still counts then, so admins can sign in.
func (s *Server) authUI(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			tok, err := s.st.VerifySession(r.Context(), c.Value, s.cfg.Now())
			if err == nil {
				if !s.limiter.allow(tok.ID, s.cfg.Now()) {
					s.metrics.rateLimited.Add(1)
					http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
					return
				}
				next(w, r.WithContext(withPrincipal(r, principal{token: tok})))
				return
			}
			if !errors.Is(err, store.ErrNotFound) {
				s.internalError(w, err)
				return
			}
		}
		if s.cfg.OpenUI {
			next(w, r.WithContext(withPrincipal(r, principal{open: true})))
			return
		}
		back := r.URL.RequestURI()
		if r.Method == http.MethodPost {
			back = path.Dir(r.URL.Path) // the page with the form
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(back), http.StatusSeeOther)
	})
}

// safeNext keeps post-login redirects on this site. Browsers treat a
// backslash like "/" and drop tabs and newlines, so either could turn a path into
// "//host"; such values, raw or percent-encoded, are refused.
func safeNext(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil ||
		!strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || unsafePath(v) || unsafePath(u.Path) {
		return "/"
	}
	return v
}

func unsafePath(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f })
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "login", pageData{Title: "Sign in", Data: safeNext(r.URL.Query().Get("next"))})
}

// csrf rejects cross-site form posts using Sec-Fetch-Site, falling back to
// comparing Origin with Host for older browsers. Requests without either
// come from non-browser clients, which have no cookies to abuse.
var csrf = http.NewCrossOriginProtection()

func sameOrigin(r *http.Request) bool { return csrf.Check(r) == nil }

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	secret := strings.TrimSpace(r.PostForm.Get("token"))
	tok, err := s.st.VerifyToken(r.Context(), secret, s.cfg.Now())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internalError(w, err)
		return
	}
	if err != nil || (tok.Scope != store.ScopeRead && tok.Scope != store.ScopeAdmin) {
		s.metrics.authFailures.Add(1)
		s.render(w, r, http.StatusUnauthorized, "login", pageData{Title: "Sign in", Error: "That token is not a valid read or admin token.", Data: next})
		return
	}
	now := s.cfg.Now()
	session, err := s.st.CreateSession(r.Context(), tok.ID, now, now.Add(sessionFor))
	if err != nil {
		s.internalError(w, err)
		return
	}
	setCookie(w, r, cookieName, session, int(sessionFor.Seconds()))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(cookieName); err == nil {
		if err := s.st.EndSession(r.Context(), c.Value); err != nil {
			s.internalError(w, err)
			return
		}
	}
	setCookie(w, r, cookieName, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// setCookie uses SameSite=Lax so links from a pull request or Slack open
// signed in. Browsers still leave the cookie out of cross-site posts, and
// every post is checked by sameOrigin.
func setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode})
}

func withPrincipal(r *http.Request, p principal) context.Context {
	return context.WithValue(r.Context(), ctxKey{}, p)
}

type leaderboardData struct {
	Suite  string
	State  string
	Tests  []store.TestStatus
	Runs   []store.RunInfo
	Counts map[string]int
	// Costs are those of the last Days days.
	Costs store.CostSummary
	Days  int
}

func (s *Server) leaderboard(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if state == "" {
		state = "flaky,broken"
	}
	states, err := parseStates(state)
	if err != nil {
		s.render(w, r, http.StatusBadRequest, "leaderboard", pageData{Title: "Flaky tests", Error: err.Error(), Data: leaderboardData{}})
		return
	}
	d := leaderboardData{Suite: q.Get("suite"), State: state}
	if d.Tests, err = s.st.Statuses(r.Context(), store.Filter{Suite: d.Suite, States: states, Limit: 500}, s.cfg.Now()); err != nil {
		s.internalError(w, err)
		return
	}
	if d.Runs, err = s.st.Runs(r.Context(), store.RunFilter{Suite: d.Suite, Limit: 20}); err != nil {
		s.internalError(w, err)
		return
	}
	d.Days = int(s.cfg.Score.Window / (24 * time.Hour))
	if d.Costs, err = s.st.Costs(r.Context(), "", d.Suite, s.cfg.Now().Add(-s.cfg.Score.Window)); err != nil {
		s.internalError(w, err)
		return
	}
	counts, err := s.st.StateCounts(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	d.Counts = map[string]int{}
	for st, n := range counts {
		d.Counts[string(st)] = n
	}
	s.render(w, r, http.StatusOK, "leaderboard", pageData{Title: "Flaky tests", Data: d})
}

type testData struct {
	store.TestDetail
	Form   quarantineFields
	Broken bool
	// Ended is when the test left quarantine because it was stable, after
	// EndedRuns passed runs; zero if it did not.
	Ended     time.Time
	EndedRuns int
	Trend     *testTrend
}

// quarantineFields are the values shown in the quarantine form.
type quarantineFields struct {
	Mode, Reason, Owner, Days string
}

const (
	defaultDays = 28
	maxDays     = 3650
	maxReason   = 500
	maxOwner    = 100
)

func (s *Server) testPage(w http.ResponseWriter, r *http.Request) {
	s.showTest(w, r, http.StatusOK, "", nil)
}

// showTest renders the test page. form, when set, is refused input shown
// again next to msg.
func (s *Server) showTest(w http.ResponseWriter, r *http.Request, code int, msg string, form *quarantineFields) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	t, err := s.st.Test(r.Context(), id, 100, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	d := testData{TestDetail: t, Form: quarantineFields{Mode: store.ModeMuteKnown, Days: strconv.Itoa(defaultDays)}}
	d.Broken = slices.ContainsFunc(t.Statuses, func(st store.TestStatus) bool { return st.State == score.Broken })
	if q := t.Quarantine; q != nil {
		d.Form = quarantineFields{Mode: q.Mode, Reason: q.Reason, Owner: q.OwnerGiven, Days: "0"}
		if !q.ExpiresAt.IsZero() {
			d.Form.Days = strconv.Itoa(int(math.Ceil(q.ExpiresAt.Sub(s.cfg.Now()).Hours() / 24)))
		}
	} else if d.Ended, d.EndedRuns, err = s.st.QuarantineEnded(r.Context(), id); err != nil {
		s.internalError(w, err)
		return
	}
	if form != nil {
		d.Form = *form
	}
	if d.Trend, err = s.testTrend(r, id); err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, r, code, "test", pageData{Title: d.Key, Error: msg, Data: d})
}

// adminForm admits a form post from this site by a signed-in admin. OpenUI
// alone is not enough: the change needs a name for the audit trail.
func (s *Server) adminForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !principalFrom(r.Context()).isAdmin() {
			http.Error(w, "sign in with an admin token to change quarantine", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		next(w, r)
	}
}

func (s *Server) quarantineForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f := quarantineFields{
		Mode:   r.PostForm.Get("mode"),
		Reason: strings.TrimSpace(r.PostForm.Get("reason")),
		Owner:  strings.TrimSpace(r.PostForm.Get("owner")),
		Days:   strings.TrimSpace(r.PostForm.Get("days")),
	}
	days, err := strconv.Atoi(f.Days)
	msg := ""
	switch {
	case !store.ValidMode(f.Mode):
		msg = "Mode must be mute-known, mute or skip."
	case err != nil || days < 0 || days > maxDays:
		msg = fmt.Sprintf("Days must be a number from 0 to %d; 0 means no expiry.", maxDays)
	case utf8.RuneCountInString(f.Reason) > maxReason:
		msg = fmt.Sprintf("Keep the reason under %d characters.", maxReason)
	case utf8.RuneCountInString(f.Owner) > maxOwner:
		msg = fmt.Sprintf("Keep the owner under %d characters.", maxOwner)
	}
	if msg != "" {
		s.showTest(w, r, http.StatusBadRequest, msg, &f)
		return
	}
	now := s.cfg.Now()
	var expires time.Time
	if days > 0 {
		expires = now.AddDate(0, 0, days)
	}
	s.afterForm(w, r, id, s.st.Quarantine(r.Context(), store.QuarantineRequest{
		TestRef: store.TestRef{TestID: id}, Mode: f.Mode, Source: store.SourceManual, Reason: f.Reason, Owner: f.Owner,
		ExpiresAt: expires, Actor: principalFrom(r.Context()).actor(),
	}, now))
}

func (s *Server) unquarantineForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.afterForm(w, r, id, s.st.Unquarantine(r.Context(), store.TestRef{TestID: id}, principalFrom(r.Context()).actor(), s.cfg.Now()))
}

// afterForm goes back to the test page. "Not found" goes there too: either
// the page answers 404, or someone else already removed the entry and the
// page shows that.
func (s *Server) afterForm(w http.ResponseWriter, r *http.Request, id int64, err error) {
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tests/%d", id), http.StatusSeeOther)
}

const maxRunRows = 1000

type runData struct {
	store.RunSummary
	More int // tests left out of the page
}

func (s *Server) runPage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	pending := !s.settle(r.Context(), summaryWait, id)
	sum, err := s.st.RunSummary(r.Context(), id, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	sum.Pending = pending
	d := runData{RunSummary: sum, More: max(0, len(sum.Tests)-maxRunRows)}
	d.Tests = sum.Tests[:len(sum.Tests)-d.More]
	s.render(w, r, http.StatusOK, "run", pageData{Title: fmt.Sprintf("Run %d", id), Data: d})
}
