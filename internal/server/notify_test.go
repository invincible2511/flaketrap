package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/notify"
	"github.com/invincible2511/flaketrap/internal/store"
)

type fakeSink struct {
	name string
	max  int
	err  error
	bad  string // reject batches holding this test
	got  []notify.Event
}

func (f *fakeSink) Name() string  { return f.name }
func (f *fakeSink) MaxBatch() int { return f.max }
func (f *fakeSink) Send(_ context.Context, events []notify.Event) error {
	if f.err != nil {
		return f.err
	}
	for _, e := range events {
		if f.bad != "" && e.Test == f.bad {
			return notify.ErrRejected
		}
	}
	f.got = append(f.got, events...)
	return nil
}

func (f *fakeSink) take() []string {
	var out []string
	for _, e := range f.got {
		out = append(out, e.Type+" "+e.Test)
	}
	f.got = nil
	slices.Sort(out)
	return out
}

// uploadStates makes pkg::TestFlaky FLAKY and pkg::TestBroken BROKEN.
func uploadStates(t *testing.T, e *env) {
	t.Helper()
	file := writeReport(t, `<testsuite name="s"><testcase classname="pkg" name="TestOK"/><testcase classname="pkg" name="TestOK2"/>`+
		`<testcase classname="pkg" name="TestFlaky"><failure message="boom"/></testcase><testcase classname="pkg" name="TestFlaky"/>`+
		`<testcase classname="pkg" name="TestBroken"><failure message="boom"/></testcase></testsuite>`)
	for i := range 12 {
		meta := api.UploadMeta{Suite: "api", Branch: "main", SHA: fmt.Sprintf("sha%d", i), RunID: fmt.Sprint(i),
			StartedAt: now.Add(time.Duration(i-12) * time.Hour)}
		if _, err := e.client(e.ingest).Upload(context.Background(), meta, []string{file}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNotifications(t *testing.T) {
	ctx := context.Background()
	clock := now
	slack, hook := &fakeSink{name: "slack", max: 1000}, &fakeSink{name: "webhook", max: 1, err: errors.New("down")}
	e := newEnv(t, func(c *Config) {
		c.Now = func() time.Time { return clock }
		c.Sinks = []notify.Sink{hook, slack}
		c.RemindBefore = 72 * time.Hour
		c.PublicURL = "https://ft.example.com/"
	})
	expect := func(step string, f *fakeSink, want ...string) {
		t.Helper()
		if got := f.take(); !slices.Equal(got, want) {
			t.Fatalf("%s: %s got %q, want %q", step, f.name, got, want)
		}
	}
	uploadStates(t, e)
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}

	if err := e.srv.notifyPending(ctx); err == nil {
		t.Fatal("failing sink reported no error")
	}
	if u := slack.got[0].URL; u != fmt.Sprintf("https://ft.example.com/tests/%d", slack.got[0].TestID) {
		t.Errorf("url = %q", u)
	}
	both := []string{"test.broken pkg::TestBroken", "test.flaky pkg::TestFlaky"}
	expect("a failing sink does not stop the other", slack, both...)

	hook.err = nil
	if err := e.srv.notifyPending(ctx); err != nil {
		t.Fatal(err)
	}
	expect("the failed sink catches up", hook, both...)
	expect("nothing is sent twice", slack)

	for _, key := range []string{"pkg::TestBroken", "pkg::TestFlaky"} {
		if err := e.st.Quarantine(ctx, store.QuarantineRequest{TestRef: store.TestRef{Suite: "api", Key: key},
			ExpiresAt: now.Add(10 * 24 * time.Hour)}, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.notifyPending(ctx); err != nil {
		t.Fatal(err)
	}
	expect("quarantine does not repeat a known failure", slack)

	clock = now.Add(8 * 24 * time.Hour)
	for range 2 {
		if err := e.srv.notifyPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	expect("one reminder each", slack, "quarantine.expiring pkg::TestBroken", "quarantine.expiring pkg::TestFlaky")
}

func TestNotifyQuarantinedTestTurnsBroken(t *testing.T) {
	ctx := context.Background()
	slack := &fakeSink{name: "slack", max: 1000}
	e := newEnv(t, func(c *Config) { c.Sinks = []notify.Sink{slack} })
	uploadStates(t, e)
	for _, key := range []string{"pkg::TestBroken", "pkg::TestFlaky"} {
		if err := e.st.Quarantine(ctx, store.QuarantineRequest{TestRef: store.TestRef{Suite: "api", Key: key}}, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.notifyPending(ctx); err != nil {
		t.Fatal(err)
	}
	if got := slack.take(); !slices.Equal(got, []string{"quarantine.broken pkg::TestBroken"}) {
		t.Fatalf("got %q", got)
	}
}

func TestNotifyAutoQuarantine(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name     string
		maxTests int
		want     []string
	}{
		{"a test quarantined as it turns flaky is announced", 50, []string{"test.broken pkg::TestBroken", "test.flaky pkg::TestFlaky"}},
		{"the cap is announced once", 0, []string{"autoquarantine.over_limit ", "test.broken pkg::TestBroken", "test.flaky pkg::TestFlaky"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			slack := &fakeSink{name: "slack", max: 1000}
			e := newEnv(t, func(c *Config) {
				c.Sinks = []notify.Sink{slack}
				c.AutoQuarantine = true
				c.AutoConfig = store.AutoQuarantineConfig{For: time.Hour, MaxShare: 0.02, MaxTests: tt.maxTests}
			})
			uploadStates(t, e)
			for range 2 {
				if err := e.srv.fullRescore(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := e.srv.notifyPending(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got := slack.take(); !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNotifyAfterAnExpiredQuarantine(t *testing.T) {
	ctx := context.Background()
	slack := &fakeSink{name: "slack", max: 1000}
	e := newEnv(t, func(c *Config) {
		c.Sinks = []notify.Sink{slack}
		c.AutoQuarantine = true
	})
	uploadStates(t, e)
	month := 30 * 24 * time.Hour
	if err := e.st.Quarantine(ctx, store.QuarantineRequest{TestRef: store.TestRef{Suite: "api", Key: "pkg::TestFlaky"},
		ExpiresAt: now.Add(-month)}, now.Add(-2*month)); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.fullRescore(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.notifyPending(ctx); err != nil {
		t.Fatal(err)
	}
	if got := slack.take(); !slices.Contains(got, "test.flaky pkg::TestFlaky") {
		t.Fatalf("got %q, want the new flake announced", got)
	}
}

func TestNotifyRejectedBatchDoesNotBlockOthers(t *testing.T) {
	ctx := context.Background()
	hook := &fakeSink{name: "webhook", max: 1, bad: "pkg::TestBroken"}
	e := newEnv(t, func(c *Config) { c.Sinks = []notify.Sink{hook} })
	uploadStates(t, e)
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.notifyPending(ctx); !errors.Is(err, notify.ErrRejected) {
		t.Fatalf("err = %v, want the rejection", err)
	}
	if got := hook.take(); !slices.Equal(got, []string{"test.flaky pkg::TestFlaky"}) {
		t.Fatalf("got %q", got)
	}
}

func TestNotifyIsolatesARejectedEvent(t *testing.T) {
	ctx := context.Background()
	hook := &fakeSink{name: "webhook", max: 1000, bad: "t617"}
	e := newEnv(t, nil)
	var events []notify.Event
	for i := range 1000 {
		events = append(events, notify.Event{ID: fmt.Sprint(i), Test: fmt.Sprintf("t%d", i)})
	}
	if err := e.srv.deliver(ctx, e.st, hook, events); !errors.Is(err, notify.ErrRejected) {
		t.Fatalf("err = %v, want the rejection", err)
	}
	if len(hook.got) != 999 {
		t.Fatalf("%d events delivered, want 999", len(hook.got))
	}
	hook.got = nil
	if err := e.srv.deliver(ctx, e.st, hook, events); !errors.Is(err, notify.ErrRejected) || len(hook.got) != 0 {
		t.Fatalf("next pass: %v, %d events repeated", err, len(hook.got))
	}
	before := e.srv.metrics.notifyErrors.Load()
	if err := e.srv.deliver(ctx, e.st, &fakeSink{name: "down", max: 1000, err: notify.ErrRejected}, events); err == nil {
		t.Fatal("no error from a sink that refuses everything")
	}
	if n := e.srv.metrics.notifyErrors.Load() - before; n > maxRejected {
		t.Fatalf("%d requests to a sink that refuses everything", n)
	}
}

func TestNotifyRecordsEarlierDeliveriesFirst(t *testing.T) {
	ctx := context.Background()
	slack := &fakeSink{name: "slack", max: 1000}
	e := newEnv(t, func(c *Config) { c.Sinks = []notify.Sink{slack} })
	uploadStates(t, e)
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := e.srv.events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if events[0].Type != notify.TestBroken {
		t.Errorf("first event = %s, want the most important", events[0].Type)
	}
	e.srv.unrecorded["slack"] = eventIDs(events)
	if err := e.srv.notifyPending(ctx); err != nil {
		t.Fatal(err)
	}
	if got := slack.take(); len(got) != 0 || len(e.srv.unrecorded) != 0 {
		t.Fatalf("resent %q, still unrecorded %v", got, e.srv.unrecorded)
	}
}

type blockingSink struct{ started chan struct{} }

func (blockingSink) Name() string  { return "slow" }
func (blockingSink) MaxBatch() int { return 1000 }
func (b blockingSink) Send(ctx context.Context, _ []notify.Event) error {
	b.started <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func TestSlowSinkDoesNotBlockScoring(t *testing.T) {
	sink := blockingSink{make(chan struct{}, 1)}
	e := newEnv(t, func(c *Config) {
		c.Sinks = []notify.Sink{sink}
		c.RescoreEvery = 10 * time.Millisecond
	})
	uploadStates(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.srv.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-sink.started:
	case <-time.After(20 * time.Second):
		t.Fatal("nothing sent")
	}
	before := e.srv.metrics.rescores.Load()
	if _, err := e.client(e.ingest).Upload(ctx, api.UploadMeta{Suite: "api", RunID: "late"}, []string{writeReport(t, reportXML)}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); e.srv.metrics.rescores.Load() == before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("scoring waits for the receiver")
		}
	}
}

func TestEndQuarantine(t *testing.T) {
	ctx := context.Background()
	for _, on := range []bool{true, false} {
		clock := now
		slack := &fakeSink{name: "slack", max: 1000}
		e := newEnv(t, func(c *Config) {
			c.Now = func() time.Time { return clock }
			c.Sinks = []notify.Sink{slack}
			c.EndQuarantine = on
		})
		file := writeReport(t, `<testsuite name="s"><testcase classname="pkg" name="TestFlaky"/></testsuite>`)
		upload := func(i int) {
			t.Helper()
			meta := api.UploadMeta{Suite: "api", Branch: "main", SHA: fmt.Sprintf("sha%d", i), RunID: fmt.Sprint(i),
				StartedAt: now.Add(time.Duration(i+1) * time.Hour)}
			if _, err := e.client(e.ingest).Upload(ctx, meta, []string{file}); err != nil {
				t.Fatal(err)
			}
		}
		clock = now.Add(8 * 24 * time.Hour)
		upload(0)
		if err := e.st.Quarantine(ctx, store.QuarantineRequest{TestRef: store.TestRef{Suite: "api", Key: "pkg::TestFlaky"}, Owner: "@db"}, now); err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			upload(i + 1)
		}
		if err := e.srv.fullRescore(ctx, time.Time{}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := e.srv.notifyPending(ctx); err != nil {
				t.Fatal(err)
			}
		}
		var want []string
		if on {
			want = []string{"quarantine.ended pkg::TestFlaky"}
		}
		if got := slack.take(); !slices.Equal(got, want) {
			t.Fatalf("on=%v: got %q, want %q", on, got, want)
		}
		if left := len(e.quarantined()); left != 1-len(want) {
			t.Fatalf("on=%v: %d entries left", on, left)
		}
		b := e.browser()
		b.login(e.read)
		if _, body := b.get(e.testPath()); strings.Contains(body, "stable for 21 runs") != on {
			t.Fatalf("on=%v: the test page is wrong about the end of the quarantine", on)
		}
	}
}
