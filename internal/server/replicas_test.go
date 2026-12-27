package server

import (
	"context"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/notify"
	"github.com/invincible2511/flaketrap/internal/store"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

// replica starts another server on the database of e.
func (e *env) replica() *env {
	e.t.Helper()
	st, err := store.Open(context.Background(), e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { st.Close() })
	cfg := e.srv.cfg
	cfg.Store = st
	srv, err := New(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	e.t.Cleanup(ts.Close)
	other := *e
	other.st, other.srv, other.ts = st, srv, ts
	return &other
}

// both runs fn on two servers at the same time.
func both(t *testing.T, a, b *env, fn func(*env) error) {
	t.Helper()
	var wg sync.WaitGroup
	for _, e := range []*env{a, b} {
		wg.Go(func() {
			if err := fn(e); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

// countingSink is safe for two servers.
type countingSink struct {
	mu  sync.Mutex
	ids []string
}

func (*countingSink) Name() string  { return "count" }
func (*countingSink) MaxBatch() int { return 1 }
func (c *countingSink) Send(_ context.Context, events []notify.Event) error {
	time.Sleep(20 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = append(c.ids, eventIDs(events)...)
	return nil
}

func TestReplicasShareTheWork(t *testing.T) {
	testdb.Postgres(t)
	ctx := context.Background()
	sink := &countingSink{}
	a := newEnv(t, func(c *Config) {
		c.Sinks = []notify.Sink{sink}
		c.AutoQuarantine = true
		c.AutoConfig = store.AutoQuarantineConfig{For: time.Hour, MaxShare: 0.02}
	})
	b := a.replica()
	uploadStates(t, a)

	// The second server sees what the first one stored.
	if ids := b.pending(); len(ids) != 12 {
		t.Fatalf("%d pending runs, want 12", len(ids))
	}
	both(t, a, b, func(e *env) error { return e.srv.scorePending(ctx) })
	if n := a.srv.metrics.rescores.Load() + b.srv.metrics.rescores.Load(); n != 1 {
		t.Errorf("%d passes over the same runs, want 1", n)
	}

	started := time.Now().Truncate(time.Millisecond)
	both(t, a, b, func(e *env) error { return e.srv.fullRescore(ctx, started) })
	if n := a.srv.metrics.rescores.Load() + b.srv.metrics.rescores.Load(); n != 2 {
		t.Errorf("%d full rescores, want 1", n-1)
	}

	for range 2 {
		both(t, a, b, func(e *env) error { return e.srv.notifyPending(ctx) })
	}
	slices.Sort(sink.ids)
	if n := len(sink.ids); n != 3 || len(slices.Compact(sink.ids)) != 3 {
		t.Errorf("%d events sent, want the cap, the broken and the flaky test once each", n)
	}
}

func TestQuarantineListSeesUploadsToAnotherReplica(t *testing.T) {
	testdb.Postgres(t)
	a := newEnv(t, nil)
	b := a.replica()
	a.uploadOne()
	if resp, body := b.do("GET", "/api/v1/quarantine?suite=api", b.read, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if ids := a.pending(); len(ids) != 0 {
		t.Errorf("answered before %v were scored", ids)
	}
}

func TestSettleNoticesAnotherReplica(t *testing.T) {
	testdb.Postgres(t)
	a := newEnv(t, nil)
	b := a.replica()
	run := a.uploadOne()
	ctx := context.Background()
	// b scores the run and keeps the lock, as before a long full rescore.
	started, done := make(chan struct{}), make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- b.st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
			close(started)
			time.Sleep(500 * time.Millisecond) // a waits for the lock by then
			_, err := st.RescoreRuns(ctx, []int64{run}, now, b.srv.cfg.Score, b.srv.cfg.Protected)
			<-done
			return err
		})
	}()
	<-started
	start := time.Now()
	if !a.srv.settle(ctx, time.Minute, run) {
		t.Error("not settled")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("waited %v for a lock that no longer mattered", d)
	}
	close(done)
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

func TestReplicasStartingTogether(t *testing.T) {
	testdb.Postgres(t)
	a := newEnv(t, func(c *Config) { c.RescoreEvery = 20 * time.Millisecond })
	b := a.replica()
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, e := range []*env{a, b} {
		wg.Go(func() { e.srv.Run(ctx) })
	}
	defer func() { stop(); wg.Wait() }()
	var uploads sync.WaitGroup
	for i := range 20 {
		e := []*env{a, b}[i%2]
		uploads.Go(func() {
			if _, err := e.client(e.ingest).Upload(ctx, api.UploadMeta{Suite: "api", RunID: itoa(int64(i))}, []string{writeReport(t, reportXML)}); err != nil {
				t.Error(err)
			}
		})
	}
	uploads.Wait()
	for start := time.Now(); len(a.pending()) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatalf("still pending: %v", a.pending())
		}
	}
	if n := a.srv.metrics.rescoreErrors.Load() + b.srv.metrics.rescoreErrors.Load(); n != 0 {
		t.Errorf("%d failed passes", n)
	}
}
