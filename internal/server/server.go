// Package server serves the flaketrap HTTP API and web UI, and runs the
// background rescorer.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	// EndQuarantine takes tests out of quarantine once they are stable.
	EndQuarantine bool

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
	// PublicURL is the UI address used for links in events and for assistants.
	PublicURL string
	// Version is what the server tells AI assistants about itself.
	Version string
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
	// pass closes when the pass requested by scoreSoon ends.
	pass chan struct{}
	// bg ends when Run returns.
	bg     context.Context
	stopBG context.CancelFunc
	// uploads bounds how many uploads are parsed at once; one of the largest
	// allowed size needs about a gigabyte.
	uploads chan struct{}
	// searches bounds how many searches run at once, so that they leave
	// database connections for the uploads. One waits at most searchWait.
	searches   chan struct{}
	searchWait time.Duration
	// unrecorded holds, per sink, events that were delivered but could not
	// be recorded as sent. Only notifyPending uses it.
	unrecorded map[string][]string

	// notCounted are scored runs whose costs wait until costsAfter. mu guards
	// both.
	notCounted []int64
	costsAfter time.Time
	// costPause is the pause after counting costs, as a multiple of the time
	// that it took.
	costPause time.Duration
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
	bg, stopBG := context.WithCancel(context.Background())
	return &Server{
		bg:      bg,
		stopBG:  stopBG,
		uploads: make(chan struct{}, maxParallelUploads),

		searches:   make(chan struct{}, maxParallelSearches),
		searchWait: 10 * time.Second,

		cfg:     cfg,
		st:      cfg.Store,
		log:     cfg.Log,
		limiter: newLimiter(cfg.RatePerSecond, cfg.Burst),
		ui:      u,

		unrecorded: map[string][]string{},
		// Counting reads the failures of weeks however small the upload was,
		// so on a busy server it gets a tenth of the time.
		costPause: 9,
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
	mux.Handle("GET /api/v1/setup", apiScopes(s.setup, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/ci-runs", apiScopes(s.listCIRuns, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/runs/{id}/summary", apiScopes(s.runSummary, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/quarantine", apiScopes(s.listQuarantine, store.ScopeIngest, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("POST /api/v1/quarantine", apiScopes(s.addQuarantine, store.ScopeAdmin))
	mux.Handle("DELETE /api/v1/quarantine", apiScopes(s.removeQuarantine, store.ScopeAdmin))
	mux.Handle("GET /api/v1/tests", apiScopes(s.listTests, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/errors", apiScopes(s.listErrors, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/trends", apiScopes(s.trends, store.ScopeRead, store.ScopeAdmin))
	mux.Handle("GET /api/v1/tests/{id}", apiScopes(s.testDetail, store.ScopeRead, store.ScopeAdmin))

	mux.Handle("POST /mcp", s.mcpHandler())

	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.Handle("GET /static/", s.ui.static())
	mux.Handle("GET /{$}", s.authUI(s.leaderboard))
	mux.Handle("GET /errors", s.authUI(s.errorsPage))
	mux.Handle("GET /trends", s.authUI(s.trendsPage))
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
		if _, err := r.Cookie(oldCookie); err == nil {
			setCookie(w, r, oldCookie, "", -1)
		}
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
	if store.IsBusy(err) {
		s.log.Warn("request refused: the database is not available", "err", err)
		writeBusy(w)
		return
	}
	s.log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, "server is busy; try again")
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

// Requests wait this long for runs to be scored before they answer with the
// states of the last pass.
const (
	summaryWait    = 2 * time.Second
	quarantineWait = 20 * time.Second
)

// settlePoll is how often a waiting request looks whether another server has
// scored its runs.
const settlePoll = 250 * time.Millisecond

// settle has ids scored now, so a request right after an upload sees current
// states. It waits at most wait and reports whether they are scored.
func (s *Server) settle(ctx context.Context, wait time.Duration, ids ...int64) bool {
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for first := true; ; first = false {
		pending, err := s.st.AnyPending(ctx, ids...)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("cannot tell which runs are scored", "err", err)
			}
			return false
		}
		if !pending {
			return true
		}
		if !first {
			// The runs came in after the pass began, or it failed; do not
			// spin on that.
			select {
			case <-time.After(50 * time.Millisecond):
			case <-timeout.C:
				return false
			}
		}
		select {
		case <-s.scoreSoon():
		case <-time.After(settlePoll):
		case <-timeout.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// scoreSoon starts a pass in the background unless a requested one is still
// running, and returns a channel that closes when it ends. The pass does not
// use a request's context: a client that gives up must not undo the work
// others wait for.
func (s *Server) scoreSoon() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pass != nil {
		return s.pass
	}
	done := make(chan struct{})
	s.pass = done
	go func() {
		if err := s.scorePending(s.bg); err != nil && s.bg.Err() == nil {
			s.log.Error("rescore failed", "err", err)
		}
		s.mu.Lock()
		s.pass = nil
		s.mu.Unlock()
		close(done)
	}()
	return done
}

// scorePending scores every run waiting for the rescorer, and counts the costs
// of scored runs when it is time to.
func (s *Server) scorePending(ctx context.Context) error {
	if ids, err := s.st.PendingRuns(ctx); err != nil || len(ids) == 0 && !s.costsDue() {
		return err
	}
	return s.st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
		ids, err := st.PendingRuns(ctx)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			start := time.Now()
			_, err = st.RescoreRuns(ctx, ids, s.cfg.Now(), s.cfg.Score, s.cfg.Protected)
			s.metrics.observeRescore(time.Since(start), err)
			if err != nil {
				return err
			}
			s.mu.Lock()
			s.notCounted = append(s.notCounted, ids...)
			s.mu.Unlock()
		}
		if s.costsDue() {
			s.updateCosts(ctx, st, false)
		}
		return nil
	})
}

func (s *Server) costsDue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.notCounted) > 0 && !time.Now().Before(s.costsAfter)
}

// updateCosts counts the costs of the runs that wait for it, or of all. It
// only logs an error, because everything else works without.
func (s *Server) updateCosts(ctx context.Context, st *store.Store, all bool) {
	s.mu.Lock()
	ids := s.notCounted
	s.notCounted = nil
	s.mu.Unlock()
	if all {
		ids = nil
	}
	start := time.Now()
	if err := st.UpdateCosts(ctx, s.cfg.Now(), s.cfg.Score.Window, ids); err != nil && ctx.Err() == nil {
		s.log.Warn("could not work out what flaky tests cost", "err", err)
	}
	s.mu.Lock()
	s.costsAfter = time.Now().Add(s.costPause * time.Since(start))
	s.mu.Unlock()
}

// due reports whether job has to run: every so often, and once after each
// start, because a server may start with other settings.
func (s *Server) due(ctx context.Context, job store.Job, started time.Time, every time.Duration) (bool, error) {
	last, err := s.st.LastRun(ctx, job)
	if err != nil {
		return false, err
	}
	now, err := s.st.Now(ctx)
	if err != nil {
		return false, err
	}
	since := now.Sub(last)
	// This server's own clock only measures how long ago it started.
	begun := now.Add(-time.Since(started)).Truncate(time.Millisecond)
	// A time in the future comes from a clock that was wrong.
	return last.Before(begun) || since >= every || since < -time.Minute, nil
}

// fullRescore scores every test, unless a server did so after started and
// less than FullRescoreEvery ago.
func (s *Server) fullRescore(ctx context.Context, started time.Time) error {
	if due, err := s.due(ctx, store.JobFullRescore, started, s.cfg.FullRescoreEvery); err != nil || !due {
		return err
	}
	return s.st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
		// Another server may have done it while this one waited.
		if due, err := s.due(ctx, store.JobFullRescore, started, s.cfg.FullRescoreEvery); err != nil || !due {
			return err
		}
		at, err := st.Now(ctx)
		if err != nil {
			return err
		}
		start := time.Now()
		now := s.cfg.Now()
		n, err := st.Rescore(ctx, now, s.cfg.Score, s.cfg.Protected)
		s.metrics.observeRescore(time.Since(start), err)
		if err != nil {
			return err
		}
		s.updateCosts(ctx, st, true)
		if err := st.FindErrorIDs(ctx); err != nil {
			return err
		}
		s.log.Info("full rescore", "statuses", n, "took", time.Since(start).Round(time.Millisecond))
		if s.cfg.EndQuarantine {
			n, err := st.EndStable(ctx, s.cfg.Score, now)
			if err != nil {
				return err
			}
			if n > 0 {
				s.log.Info("ended the quarantine of stable tests", "tests", n)
			}
		}
		if s.cfg.AutoQuarantine {
			res, err := st.AutoQuarantine(ctx, s.cfg.AutoConfig, now)
			if err != nil {
				return err
			}
			if res.Added > 0 {
				s.log.Info("auto-quarantined flaky tests", "added", res.Added)
			}
			for _, suite := range res.OverLimit {
				s.log.Warn("too many flaky tests to auto-quarantine; look for a systemic failure", "suite", suite.String())
			}
		}
		return st.SetLastRun(ctx, store.JobFullRescore, at)
	})
}

// cleanup deletes what is past its retention once a day, on one server.
func (s *Server) cleanup(ctx context.Context, started time.Time) error {
	_, err := s.st.TryLock(ctx, store.LockCleanup, func(st *store.Store) error {
		if due, err := s.due(ctx, store.JobCleanup, started, 24*time.Hour); err != nil || !due {
			return err
		}
		at, err := st.Now(ctx)
		if err != nil {
			return err
		}
		n, err := st.Retain(ctx, s.cfg.Now().Add(-s.cfg.Retention), 0)
		if err != nil {
			return err
		}
		if n > 0 {
			s.log.Info("deleted old results", "results", n)
		}
		if _, err := st.PruneSent(ctx, s.cfg.Now().Add(-sentKeep)); err != nil {
			return err
		}
		if err := st.PruneSessions(ctx, s.cfg.Now()); err != nil {
			return err
		}
		if err := st.PruneCosts(ctx, s.cfg.Now()); err != nil {
			return err
		}
		return st.SetLastRun(ctx, store.JobCleanup, at)
	})
	return err
}

// Run does the background work until ctx is cancelled: scoring new
// uploads, periodic full rescores with auto-quarantine, notifications, and
// daily retention. Servers that share a database divide it among them.
func (s *Server) Run(ctx context.Context) {
	scored := make(chan struct{}, 1)
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		// The caller closes the store next, so let a requested pass end.
		s.stopBG()
		s.mu.Lock()
		pass := s.pass
		s.mu.Unlock()
		if pass != nil {
			<-pass
		}
	}()
	if len(s.cfg.Sinks) > 0 {
		wg.Go(func() { s.notifyLoop(ctx, scored) })
	}
	try := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			s.log.Error(what+" failed; will retry", "err", err)
		}
	}
	started := time.Now()
	var cleaned time.Time
	tick := time.NewTicker(s.cfg.RescoreEvery)
	defer tick.Stop()
	for {
		try("rescore", s.scorePending(ctx))
		try("full rescore", s.fullRescore(ctx, started))
		if time.Since(cleaned) >= time.Hour {
			cleaned = time.Now()
			try("cleanup", s.cleanup(ctx, started))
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
	counts, err := s.st.StateCounts(r.Context(), store.Filter{}, s.cfg.Now())
	if err != nil {
		s.log.Error("metrics: state counts", "err", err)
	}
	pending, err := s.st.PendingRuns(r.Context())
	if err != nil {
		s.log.Error("metrics: pending runs", "err", err)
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
	p("# HELP flaketrap_pending_runs Uploaded runs waiting to be scored.")
	p("# TYPE flaketrap_pending_runs gauge")
	p("flaketrap_pending_runs %d", len(pending))
	p("# HELP flaketrap_tests Test statuses by state.")
	p("# TYPE flaketrap_tests gauge")
	for _, st := range []score.State{score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive} {
		p(`flaketrap_tests{state="%s"} %d`, strings.ToLower(string(st)), counts[st])
	}
}
