package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestNotices(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, err := s.Ingest(ctx, run(1, "s1"), []junit.Result{
		res("old", junit.Passed, 1, 0, ""), res("flaky", junit.Passed, 1, 0, ""),
		res("broken", junit.Passed, 1, 0, ""), res("ok", junit.Passed, 1, 0, ""),
	}); err != nil {
		t.Fatal(err)
	}
	setState(t, s, "old", "", score.Flaky)
	setState(t, s, "flaky", "linux", score.Flaky)
	setState(t, s, "broken", "", score.Broken)
	setState(t, s, "ok", "", score.Healthy)
	if _, err := s.db.Exec(`UPDATE test_status SET since = ? WHERE test_id <> (SELECT id FROM tests WHERE name = 'old')`, t0.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	quarantine := func(key string, expires time.Time) {
		t.Helper()
		if err := s.Quarantine(ctx, QuarantineRequest{TestRef: TestRef{Suite: "api", Key: "c::" + key}, Owner: "@team", ExpiresAt: expires}, t0); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	quarantine("broken", t0.Add(2*day))
	quarantine("flaky", t0.Add(-day)) // expired, so no longer in force
	quarantine("ok", t0.Add(10*day))
	quarantine("old", time.Time{})

	got, err := s.StateNotices(ctx, t0, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("state notices = %+v, want broken and flaky", got)
	}
	if n := got[0]; n.Key != "c::broken" || n.State != score.Broken || !n.QuarantinedAt.Equal(t0) || n.Owner != "@team" || !n.Since.Equal(t0) {
		t.Errorf("broken = %+v", n)
	}
	if n := got[1]; n.Key != "c::flaky" || n.Variant != "linux" || !n.QuarantinedAt.IsZero() || n.Repo != "o/r" {
		t.Errorf("flaky = %+v", n)
	}

	got, err = s.ExpiringNotices(ctx, t0, t0.Add(3*day))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "c::broken" || got[0].State != score.Broken || !got[0].ExpiresAt.Equal(t0.Add(2*day)) || !got[0].Since.IsZero() {
		t.Errorf("expiring = %+v", got)
	}
}

func TestSentIsPerSink(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	ids := make([]string, 1200)
	for i := range ids {
		ids[i] = fmt.Sprintf("id%d", i)
	}
	for range 2 { // marking twice is harmless
		if err := s.MarkSent(ctx, "slack", ids[:1100], t0); err != nil {
			t.Fatal(err)
		}
	}
	sent, err := s.Sent(ctx, "slack", ids)
	if err != nil || len(sent) != 1100 || !sent["id1099"] || sent["id1100"] {
		t.Fatalf("sent = %d ids, %v", len(sent), err)
	}
	if sent, err := s.Sent(ctx, "webhook", ids); err != nil || len(sent) != 0 {
		t.Fatalf("other sink = %d ids, %v", len(sent), err)
	}
	if sent, err := s.Sent(ctx, "slack", nil); err != nil || len(sent) != 0 {
		t.Fatalf("no ids = %v, %v", sent, err)
	}
	if n, err := s.PruneSent(ctx, t0); err != nil || n != 0 {
		t.Fatalf("prune at cutoff = %d, %v", n, err)
	}
	if n, err := s.PruneSent(ctx, t0.Add(time.Second)); err != nil || n != 1100 {
		t.Fatalf("prune = %d, %v", n, err)
	}
}
