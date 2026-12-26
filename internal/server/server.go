// Package server serves the flaketrap HTTP API and web UI, and runs the
// background rescorer.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/notify"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

// Config configures a Server. Zero durations and limits take the defaults
// documented on each field.
type Config struct {
	Store     *store.Store
	Protected store.Protected
	Score     score.Config
	Parse     junit.Options
	Log       *slog.Logger
	Now       func() time.Time

	// RescoreEvery is how often runs uploaded since the last pass are
	// scored (default 60s). A full rescore runs every FullRescoreEvery
	// (default 1h) so tests that stop running age out.
	RescoreEvery     time.Duration
	FullRescoreEvery time.Duration
	// Retention is how long raw results are kept (default 30 days).
	Retention time.Duration
	// AutoQuarantine enables quarantining FLAKY tests automatically.
	AutoQuarantine bool
	AutoConfig     store.AutoQuarantineConfig

	// MaxUploadBytes bounds one compressed upload (default 50 MB) and
	// MaxDecompressedBytes all of its reports together (default 500 MB).
	MaxUploadBytes       int64
	MaxDecompressedBytes int64
	// RatePerSecond and Burst limit requests per token (default 10 and 60).
	RatePerSecond float64
	Burst         int
	// OpenUI serves the UI without a token, for deployments behind an SSO
	// proxy.
	OpenUI bool

	// Sinks receive events about tests; none means no notifications.
	Sinks []notify.Sink
	// RemindBefore is how long before a quarantine expires to announce it;
	// 0 turns reminders off.
	RemindBefore time.Duration
	// PublicURL is the UI address used for links in events.
	PublicURL string
}

func (c *Config) defaults() {
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Parse.Redactor == nil {
		// The built-in secret patterns always compile.
		c.Parse.Redactor, _ = junit.NewRedactor(nil)
	}
	if c.Parse.Normalizer == nil {
		c.Parse.Normalizer, _ = identity.New(identity.DefaultStrip)
	}
	if c.Protected == nil {
		c.Protected = store.ProtectedBranches([]string{"main", "master"})
	}
	if c.Score.Window == 0 {
		c.Score = score.DefaultConfig()
	}
	if c.RescoreEvery <= 0 {
		c.RescoreEvery = time.Minute
	}
	if c.FullRescoreEvery <= 0 {
		c.FullRescoreEvery = time.Hour
	}
	if c.Retention <= 0 {
		c.Retention = 30 * 24 * time.Hour
	}
	if c.AutoConfig.For == 0 {
		c.AutoConfig = store.DefaultAutoQuarantine()
	}
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = 50 << 20
	}
	if c.MaxDecompressedBytes <= 0 {
		c.MaxDecompressedBytes = 500 << 20
	}
	if c.RatePerSecond <= 0 {
		c.RatePerSecond = 10
	}
	if c.Burst <= 0 {
		c.Burst = 60
	}
}

// Server is the HTTP server state.
type Server struct {
	cfg     Config
	st      *store.Store
	log     *slog.Logger
	limiter *limiter
	metrics metrics
	ui      *ui

	mu sync.Mutex
	// dirty holds uploaded runs until a pass that scored them has finished.
	dirty map[int64]bool
	// starting is set until the first full rescore ends: runs uploaded
	// before a restart are not in dirty.
	starting bool
	// overLimit is what the last auto-quarantine pass refused.
	overLimit []store.SuiteRef
	// scoreMu serialises rescoring, which writes test_status. A full
	// rescore can hold it for a long time, so requests take it only through
	// tryScore.
	scoreMu sync.Mutex
	// unrecorded holds, per sink, events that were delivered but could not
	// be recorded as sent. Only notifyPending uses it.
	unrecorded map[string][]string
}

// New returns a Server. Call Handler to serve and Run for background work.
func New(cfg Config) (*Server, error) {
	cfg.defaults()
	if cfg.Store == nil {
		return nil, errors.New("server: no store")
	}
	u, err := newUI()
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:     cfg,
		st:      cfg.Store,
		log:     cfg.Log,
		limiter: newLimiter(cfg.RatePerSecond, cfg.Burst),
		ui:      u,
		dirty:   map[int64]bool{},

		unrecorded: map[string][]string{},
	}, nil
}

type principal struct {
	token store.Token
	open  bool // UI request allowed without a token
}

// canRead reports whether p may read data of repo. Ingest tokens are bound
// to their repository.
func (p principal) canRead(repo string) bool {
	switch {
	case p.open:
		return true
	case p.token.Scope == store.ScopeIngest:
		return repo == p.token.Repo
	}
	return p.token.Scope == store.ScopeRead || p.token.Scope == store.ScopeAdmin
}

func (p principal) isAdmin() bool { return p.token.Scope == store.ScopeAdmin }

func (p principal) actor() string {
	if p.open {
		return "ui"
	}
	return fmt.Sprintf("token:%d:%s", p.token.ID, p.token.Name)
}

type ctxKey struct{}

func principalFrom(ctx context.Context) principal {
	p, _ := ctx.Value(ctxKey{}).(principal)
	return p
}

// Handler returns the HTTP handler with every route.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /metrics", s.serveMetrics)

	apiScopes := func(h http.HandlerFunc, scopes ...string) http.Handler {
		return s.authAPI(h, scopes...)
	}
	mux.Handle("POST /api/v1/uploads", apiScopes(s.upload, store.ScopeIngest, store.ScopeAdmin))
	mux.Handle("GET /api/v1/runs", apiScopes(s.listRuns, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/runs/{id}/summary", apiScopes(s.runSummary, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/quarantine", apiScopes(s.listQuarantine, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("POST /api/v1/quarantine", apiScopes(s.addQuarantine, store.ScopeAdmin))
	mux.Handle("DELETE /api/v1/quarantine", apiScopes(s.removeQuarantine, store.ScopeAdmin))
	mux.Handle("GET /api/v1/tests", apiScopes(s.listTests, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/tests/{id}", apiScopes(s.testDetail, store.ScopeRead, store.ScopeAdmin))

	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.Handle("GET /static/", s.ui.static())
	mux.Handle("GET /{$}", s.authUI(s.leaderboard))
	mux.Handle("GET /tests/{id}", s.authUI(s.testPage))
	mux.Handle("POST /tests/{id}/quarantine", s.authUI(s.adminForm(s.quarantineForm)))
	mux.Handle("POST /tests/{id}/unquarantine", s.authUI(s.adminForm(s.unquarantineForm)))
	mux.Handle("GET /runs/{id}", s.authUI(s.runPage))
	return s.common(mux)
}

// common sets security headers and counts responses.
func (s *Server) common(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// Not no-referrer: over plain HTTP that makes browsers send
		// "Origin: null" with our own forms, which sameOrigin refuses.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'")
		rw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rw, r)
		s.metrics.countResponse(rw.code)
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func bearer(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return ""
}

func (s *Server) authAPI(next http.HandlerFunc, scopes ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret := bearer(r)
		if secret == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="flaketrap"`)
			writeError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		tok, err := s.st.VerifyToken(r.Context(), secret, s.cfg.Now())
		if errors.Is(err, store.ErrNotFound) {
			s.metrics.authFailures.Add(1)
			w.Header().Set("WWW-Authenticate", `Bearer realm="flaketrap", error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "invalid or revoked token")
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
		if !s.limiter.allow(tok.ID, s.cfg.Now()) {
			s.metrics.rateLimited.Add(1)
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		if !slices.Contains(scopes, tok.Scope) {
			writeError(w, http.StatusForbidden, fmt.Sprintf("a %s token cannot do this", tok.Scope))
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, principal{token: tok})))
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, api.Error{Error: msg})
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.st.Ping(ctx); err != nil {
		s.log.Error("health check failed", "err", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, "ok")
}

func (s *Server) markDirty(runID int64) {
	s.mu.Lock()
	s.dirty[runID] = true
	s.mu.Unlock()
}

func (s *Server) pendingRuns() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.dirty))
}

func (s *Server) isPending(runID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty[runID] || s.starting
}

// Requests wait this long for a running pass before they answer with the
// states of the last one.
const (
	summaryWait    = 2 * time.Second
	quarantineWait = 20 * time.Second
)

// freshen scores runID now if it waits for the rescorer, so a summary read
// right after an upload shows current states. It reports whether the run is
// still pending because another pass is running.
func (s *Server) freshen(ctx context.Context, runID int64) (pending bool, err error) {
	if !s.isPending(runID) {
		return false, nil
	}
	_, err = s.tryScore(ctx, summaryWait, func() []int64 {
		if slices.Contains(s.pendingRuns(), runID) {
			return []int64{runID}
		}
		return nil
	})
	return s.isPending(runID), err
}

// tryScore scores the runs ids returns, unless another pass runs for longer
// than wait. It reports whether it got its turn.
func (s *Server) tryScore(ctx context.Context, wait time.Duration, ids func() []int64) (bool, error) {
	deadline := time.Now().Add(wait)
	for !s.scoreMu.TryLock() {
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	defer s.scoreMu.Unlock()
	return true, s.rescoreLocked(ctx, ids())
}

// scorePending scores every run waiting for the rescorer.
func (s *Server) scorePending(ctx context.Context) error {
	s.scoreMu.Lock()
	defer s.scoreMu.Unlock()
	return s.rescoreLocked(ctx, s.pendingRuns())
}

// rescoreLocked scores the tests of ids, which stay pending if it fails.
// The caller holds scoreMu.
func (s *Server) rescoreLocked(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	start := time.Now()
	_, err := s.st.RescoreRuns(ctx, ids, s.cfg.Now(), s.cfg.Score, s.cfg.Protected)
	s.metrics.observeRescore(time.Since(start), err)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		delete(s.dirty, id)
	}
	return nil
}

func (s *Server) fullRescore(ctx context.Context) error {
	s.scoreMu.Lock()
	defer s.scoreMu.Unlock()
	start := time.Now()
	now := s.cfg.Now()
	n, err := s.st.Rescore(ctx, now, s.cfg.Score, s.cfg.Protected)
	s.metrics.observeRescore(time.Since(start), err)
	if err != nil {
		return err
	}
	s.log.Info("full rescore", "statuses", n, "took", time.Since(start).Round(time.Millisecond))
	if !s.cfg.AutoQuarantine {
		return nil
	}
	res, err := s.st.AutoQuarantine(ctx, s.cfg.AutoConfig, now)
	if err != nil {
		return err
	}
	if res.Added > 0 {
		s.log.Info("auto-quarantined flaky tests", "added", res.Added)
	}
	for _, suite := range res.OverLimit {
		s.log.Warn("too many flaky tests to auto-quarantine; look for a systemic failure", "suite", suite.String())
	}
	s.mu.Lock()
	s.overLimit = res.OverLimit
	s.mu.Unlock()
	return nil
}

func (s *Server) setStarting(v bool) {
	s.mu.Lock()
	s.starting = v
	s.mu.Unlock()
}

// Run does the background work until ctx is cancelled: scoring new
// uploads, periodic full rescores with auto-quarantine, notifications, and
// daily retention.
func (s *Server) Run(ctx context.Context) {
	scored := make(chan struct{}, 1)
	var wg sync.WaitGroup
	defer wg.Wait()
	if len(s.cfg.Sinks) > 0 {
		wg.Go(func() { s.notifyLoop(ctx, scored) })
	}
	s.setStarting(true)
	if err := s.fullRescore(ctx); err != nil && ctx.Err() == nil {
		s.log.Error("full rescore failed", "err", err)
	}
	s.setStarting(false)
	tick := time.NewTicker(s.cfg.RescoreEvery)
	defer tick.Stop()
	lastFull, lastRetain := time.Now(), time.Time{}
	for {
		if time.Since(lastRetain) >= 24*time.Hour {
			lastRetain = time.Now()
			n, err := s.st.Retain(ctx, s.cfg.Now().Add(-s.cfg.Retention), 0)
			if err != nil && ctx.Err() == nil {
				s.log.Error("retention failed", "err", err)
			} else if n > 0 {
				s.log.Info("deleted old results", "results", n)
			}
			if _, err := s.st.PruneSent(ctx, s.cfg.Now().Add(-sentKeep)); err != nil && ctx.Err() == nil {
				s.log.Error("pruning sent notifications failed", "err", err)
			}
			if err := s.st.PruneSessions(ctx, s.cfg.Now()); err != nil && ctx.Err() == nil {
				s.log.Error("pruning sessions failed", "err", err)
			}
		}
		select {
		case scored <- struct{}{}:
		default: // a pass is already waiting
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := s.scorePending(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("rescore failed", "err", err)
		}
		if time.Since(lastFull) >= s.cfg.FullRescoreEvery {
			lastFull = time.Now()
			if err := s.fullRescore(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("full rescore failed", "err", err)
			}
		}
	}
}

// limiter is a token bucket per API token.
type limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[int64]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate float64, burst int) *limiter {
	return &limiter{rate: rate, burst: float64(burst), buckets: map[int64]*bucket{}}
}

func (l *limiter) allow(id int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[id]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[id] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type metrics struct {
	uploadsOK, uploadsDuplicate, uploadsFailed atomic.Int64
	authFailures, rateLimited                  atomic.Int64
	rescores, rescoreErrors                    atomic.Int64
	rescoreNanos                               atomic.Int64
	notified, notifyErrors                     atomic.Int64
	responses                                  [6]atomic.Int64 // by status class 1xx..5xx
}

func (m *metrics) countResponse(code int) {
	if c := code / 100; c >= 1 && c <= 5 {
		m.responses[c].Add(1)
	}
}

func (m *metrics) observeRescore(d time.Duration, err error) {
	m.rescores.Add(1)
	m.rescoreNanos.Store(d.Nanoseconds())
	if err != nil {
		m.rescoreErrors.Add(1)
	}
}

// serveMetrics writes Prometheus text format. It exposes counts only, no
// test names.
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	counts, err := s.st.StateCounts(r.Context())
	if err != nil {
		s.log.Error("metrics: state counts", "err", err)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	m := &s.metrics
	p := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	p("# HELP flaketrap_uploads_total Uploads by result.")
	p("# TYPE flaketrap_uploads_total counter")
	p(`flaketrap_uploads_total{result="stored"} %d`, m.uploadsOK.Load())
	p(`flaketrap_uploads_total{result="duplicate"} %d`, m.uploadsDuplicate.Load())
	p(`flaketrap_uploads_total{result="rejected"} %d`, m.uploadsFailed.Load())
	p("# HELP flaketrap_http_responses_total HTTP responses by status class.")
	p("# TYPE flaketrap_http_responses_total counter")
	for c := 1; c <= 5; c++ {
		p(`flaketrap_http_responses_total{class="%dxx"} %d`, c, m.responses[c].Load())
	}
	p("# HELP flaketrap_auth_failures_total Requests with an unknown or revoked token.")
	p("# TYPE flaketrap_auth_failures_total counter")
	p("flaketrap_auth_failures_total %d", m.authFailures.Load())
	p("# HELP flaketrap_rate_limited_total Requests refused by the per-token rate limit.")
	p("# TYPE flaketrap_rate_limited_total counter")
	p("flaketrap_rate_limited_total %d", m.rateLimited.Load())
	p("# HELP flaketrap_rescores_total Rescore passes, and failed ones.")
	p("# TYPE flaketrap_rescores_total counter")
	p("flaketrap_rescores_total %d", m.rescores.Load())
	p("flaketrap_rescore_errors_total %d", m.rescoreErrors.Load())
	p("# HELP flaketrap_rescore_last_seconds Duration of the last rescore pass.")
	p("# TYPE flaketrap_rescore_last_seconds gauge")
	p("flaketrap_rescore_last_seconds %g", time.Duration(m.rescoreNanos.Load()).Seconds())
	p("# HELP flaketrap_notifications_total Events delivered, and failed deliveries.")
	p("# TYPE flaketrap_notifications_total counter")
	p("flaketrap_notifications_total %d", m.notified.Load())
	p("flaketrap_notification_errors_total %d", m.notifyErrors.Load())
	p("# HELP flaketrap_tests Test statuses by state.")
	p("# TYPE flaketrap_tests gauge")
	for _, st := range []score.State{score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive} {
		p(`flaketrap_tests{state="%s"} %d`, strings.ToLower(string(st)), counts[st])
	}
}
