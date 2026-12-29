package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebhookIsSigned(t *testing.T) {
	var (
		header http.Header
		body   []byte
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header
		body, _ = io.ReadAll(r.Body)
	}))
	defer ts.Close()
	w, err := NewWebhook(ts.URL, "s3cret", "flaketrap/test")
	if err != nil {
		t.Fatal(err)
	}
	w.now = func() time.Time { return time.Unix(1700000000, 0) }
	if err := w.Send(context.Background(), []Event{{ID: "1", Type: TestFlaky, Suite: "api", Test: "a::b"}}); err != nil {
		t.Fatal(err)
	}
	if got := header.Get("X-Flaketrap-Timestamp"); got != "1700000000" {
		t.Errorf("timestamp = %q", got)
	}
	if got, want := header.Get("X-Flaketrap-Signature"), "sha256="+Sign("s3cret", "1700000000", body); got != want {
		t.Errorf("signature = %q, want %q", got, want)
	}
	var p Payload
	if err := json.Unmarshal(body, &p); err != nil || len(p.Events) != 1 || p.Events[0].Test != "a::b" {
		t.Errorf("payload = %s, %v", body, err)
	}
	if strings.Contains(string(body), "expires_at") {
		t.Errorf("zero expiry in payload: %s", body)
	}
}

// The expected value comes from
// printf '1700000000.{}' | openssl dgst -sha256 -hmac s3cret
func TestSignKnownValue(t *testing.T) {
	const want = "97926816e98fbb41ccb1673225ff29a2f35369099990e1b1561651e7bd097ebf"
	if got := Sign("s3cret", "1700000000", []byte("{}")); got != want {
		t.Errorf("Sign = %s, want %s", got, want)
	}
}

func TestSendFailures(t *testing.T) {
	followed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/other", func(http.ResponseWriter, *http.Request) { followed = true })
	ts := httptest.NewServer(mux)
	for _, path := range []string{"/500", "/redirect"} {
		s, err := NewSlack(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Send(context.Background(), []Event{{Type: TestFlaky}}); err == nil {
			t.Errorf("%s: no error", path)
		}
	}
	if followed {
		t.Error("redirect was followed")
	}
	ts.Close()

	s, err := NewSlack(ts.URL + "/services/T0/B0/secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), []Event{{Type: TestFlaky}}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("error must not hold the URL: %v", err)
	}
}

func TestBadConfig(t *testing.T) {
	for _, u := range []string{"", "hooks.slack.com/x", "ftp://host/secret", "http://", "://secret"} {
		if _, err := NewSlack(u); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("NewSlack(%q) = %v", u, err)
		}
	}
	if _, err := NewWebhook("https://example.com", "", ""); err == nil {
		t.Error("webhook without a secret was accepted")
	}
}

func TestSlackText(t *testing.T) {
	got := slackText([]Event{
		{Type: TestFlaky, Repo: "o/r", Suite: "api", Test: "a<!channel>`x`\nb & c", Variant: "linux", URL: "https://ft/tests/1"},
		{Type: QuarantineExpiring, Suite: "api", Test: "t", Owner: "@team", ExpiresAt: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)},
		{Type: TestBroken, Suite: "api", Test: "t", Owner: "@team"},
		{Type: QuarantineBroken, Suite: "api", Test: "t"},
		{Type: QuarantineEnded, Suite: "api", Test: "t", Owner: "@team"},
		{Type: AutoQuarantineCap, Repo: "o/r", Suite: "api"},
	})
	want := strings.Join([]string{
		":warning: `a&lt;!channel&gt;'x' b &amp; c` is now FLAKY in o/r suite api (linux) <https://ft/tests/1|open>",
		":hourglass: Quarantine of `t` in suite api ends 2026-12-29 00:00 UTC, owner @team",
		":red_circle: `t` is now BROKEN in suite api, owner @team",
		":red_circle: Quarantined test `t` is now BROKEN in suite api; its failures break the build again",
		":white_check_mark: `t` in suite api is stable, so its quarantine ended, owner @team; a failure breaks the build again",
		":rotating_light: Too many FLAKY tests to auto-quarantine in o/r suite api; look for a systemic failure",
	}, "\n")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	many := slackText(make([]Event, slackLines+5))
	if !strings.HasSuffix(many, "\nand 5 more") || strings.Count(many, "\n") != slackLines {
		t.Errorf("long message = %q", many)
	}
}

func TestEventIDSeparatesParts(t *testing.T) {
	if EventID("ab", "c") == EventID("a", "bc") {
		t.Error("different parts share an ID")
	}
}
