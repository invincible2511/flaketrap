package server

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

//go:embed templates/*.html static/*
var assets embed.FS

const cookieName = "flaketrap_token"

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
	for _, page := range []string{"login", "leaderboard", "test", "run"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+page+".html")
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
	Error    string
	Data     any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, code int, page string, d pageData) {
	d.LoggedIn = !principalFrom(r.Context()).open && principalFrom(r.Context()).token.ID != 0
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

// authUI admits requests with a read or admin token in the session cookie,
// or every request when OpenUI is set.
func (s *Server) authUI(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.OpenUI {
			next(w, r.WithContext(withPrincipal(r, principal{open: true})))
			return
		}
		c, err := r.Cookie(cookieName)
		if err == nil {
			tok, err := s.st.VerifyToken(r.Context(), c.Value, s.cfg.Now())
			if err == nil && (tok.Scope == store.ScopeRead || tok.Scope == store.ScopeAdmin) {
				if !s.limiter.allow(tok.ID, s.cfg.Now()) {
					s.metrics.rateLimited.Add(1)
					http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
					return
				}
				next(w, r.WithContext(withPrincipal(r, principal{token: tok})))
				return
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.internalError(w, err)
				return
			}
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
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
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: secret, Path: "/", MaxAge: 30 * 24 * 3600,
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: secureRequest(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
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
	if d.Tests, err = s.st.Statuses(r.Context(), store.Filter{Suite: d.Suite, States: states, Limit: 500}); err != nil {
		s.internalError(w, err)
		return
	}
	if d.Runs, err = s.st.Runs(r.Context(), store.RunFilter{Suite: d.Suite, Limit: 20}); err != nil {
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

func (s *Server) testPage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, err := s.st.Test(r.Context(), id, 100, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "test", pageData{Title: d.Key, Data: d})
}

func (s *Server) runPage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := s.freshen(r.Context(), id); err != nil {
		s.internalError(w, err)
		return
	}
	sum, err := s.st.RunSummary(r.Context(), id, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "run", pageData{Title: fmt.Sprintf("Run %d", id), Data: sum})
}
