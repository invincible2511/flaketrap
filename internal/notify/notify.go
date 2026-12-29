// Package notify delivers events about tests to Slack and to a signed
// generic webhook.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Event types.
const (
	TestFlaky          = "test.flaky"
	TestBroken         = "test.broken"
	QuarantineBroken   = "quarantine.broken"
	QuarantineExpiring = "quarantine.expiring"
	QuarantineEnded    = "quarantine.ended"
	AutoQuarantineCap  = "autoquarantine.over_limit"
)

// Event is one thing worth telling people about. ID stays the same when a
// delivery is repeated, so receivers can drop duplicates.
type Event struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Repo      string    `json:"repo,omitempty"`
	Suite     string    `json:"suite"`
	TestID    int64     `json:"test_id,omitempty"`
	Test      string    `json:"test,omitempty"`
	Variant   string    `json:"variant,omitempty"`
	State     string    `json:"state,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Owner     string    `json:"owner,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	URL       string    `json:"url,omitempty"`
}

// EventID hashes the parts that make an event unique.
func EventID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Sink delivers events. Name identifies it in the record of sent events.
// Send delivers at most MaxBatch events and either delivers all or fails.
type Sink interface {
	Name() string
	MaxBatch() int
	Send(ctx context.Context, events []Event) error
}

// newClient does not follow redirects: a signed payload or a secret Slack
// URL must only reach the configured host.
func newClient() *http.Client {
	return &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ErrRejected marks a batch the receiver refuses because of its content.
// Other batches may still be accepted.
var ErrRejected = errors.New("batch rejected")

// CheckURL reports whether raw is an http or https URL. Its error does not
// repeat the URL, because a Slack webhook URL is a secret.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("want an http or https URL")
	}
	return nil
}

func post(ctx context.Context, c *http.Client, target string, body []byte, header http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return errors.New("bad URL")
	}
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		// url.Error repeats the URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: receiver answered %s", ErrRejected, resp.Status)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("receiver answered %s", resp.Status)
	}
	return nil
}

// Webhook posts events as JSON, signed with HMAC-SHA256.
type Webhook struct {
	url, secret, userAgent string
	client                 *http.Client
	now                    func() time.Time
}

// NewWebhook returns a sink that posts to target and signs with secret.
func NewWebhook(target, secret, userAgent string) (*Webhook, error) {
	if err := CheckURL(target); err != nil {
		return nil, err
	}
	if secret == "" {
		return nil, errors.New("a signing secret is required")
	}
	return &Webhook{url: target, secret: secret, userAgent: userAgent, client: newClient(), now: time.Now}, nil
}

// Payload is the body of a webhook request.
type Payload struct {
	Events []Event `json:"events"`
}

// Name implements Sink.
func (*Webhook) Name() string { return "webhook" }

// MaxBatch implements Sink.
func (*Webhook) MaxBatch() int { return 100 }

// Send implements Sink.
func (w *Webhook) Send(ctx context.Context, events []Event) error {
	body, err := json.Marshal(Payload{Events: events})
	if err != nil {
		return err
	}
	ts := strconv.FormatInt(w.now().Unix(), 10)
	h := http.Header{}
	h.Set("User-Agent", w.userAgent)
	h.Set("X-Flaketrap-Timestamp", ts)
	h.Set("X-Flaketrap-Signature", "sha256="+Sign(w.secret, ts, body))
	return post(ctx, w.client, w.url, body, h)
}

// Sign returns the hex HMAC-SHA256 of "<timestamp>.<body>". The timestamp is
// signed so a receiver can refuse replays of an old request.
func Sign(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// Slack posts events to a Slack incoming webhook.
type Slack struct {
	url    string
	client *http.Client
}

// NewSlack returns a sink for a Slack incoming webhook URL.
func NewSlack(target string) (*Slack, error) {
	if err := CheckURL(target); err != nil {
		return nil, err
	}
	return &Slack{url: target, client: newClient()}, nil
}

// slackLines bounds one message; the rest is counted, not listed, so
// callers put the most important events first.
const slackLines = 20

// Name implements Sink.
func (*Slack) Name() string { return "slack" }

// MaxBatch implements Sink. A burst becomes one message, not many.
func (*Slack) MaxBatch() int { return 1000 }

// Send implements Sink.
func (s *Slack) Send(ctx context.Context, events []Event) error {
	body, err := json.Marshal(map[string]any{"text": slackText(events), "unfurl_links": false})
	if err != nil {
		return err
	}
	return post(ctx, s.client, s.url, body, http.Header{})
}

func slackText(events []Event) string {
	var b strings.Builder
	for i, e := range events {
		if i == slackLines {
			fmt.Fprintf(&b, "and %d more", len(events)-slackLines)
			break
		}
		b.WriteString(slackLine(e))
		b.WriteByte('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func slackLine(e Event) string {
	e.Repo, e.Suite, e.Variant, e.Owner = Clip(e.Repo, 100), Clip(e.Suite, 100), Clip(e.Variant, 100), Clip(e.Owner, 100)
	where := "suite " + slackEscape(e.Suite)
	if e.Repo != "" {
		where = slackEscape(e.Repo) + " " + where
	}
	if e.Variant != "" {
		where += " (" + slackEscape(e.Variant) + ")"
	}
	test := "`" + strings.ReplaceAll(slackEscape(Clip(e.Test, 300)), "`", "'") + "`"
	owner := ""
	if e.Owner != "" {
		owner = ", owner " + slackEscape(e.Owner)
	}
	var line string
	switch e.Type {
	case TestFlaky:
		line = fmt.Sprintf(":warning: %s is now FLAKY in %s%s", test, where, owner)
	case TestBroken:
		line = fmt.Sprintf(":red_circle: %s is now BROKEN in %s%s", test, where, owner)
	case QuarantineBroken:
		line = fmt.Sprintf(":red_circle: Quarantined test %s is now BROKEN in %s%s; its failures break the build again", test, where, owner)
	case QuarantineExpiring:
		line = fmt.Sprintf(":hourglass: Quarantine of %s in %s ends %s%s", test, where, e.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"), owner)
	case QuarantineEnded:
		line = fmt.Sprintf(":white_check_mark: %s in %s is stable, so its quarantine ended%s; a failure breaks the build again", test, where, owner)
	case AutoQuarantineCap:
		line = fmt.Sprintf(":rotating_light: Too many FLAKY tests to auto-quarantine in %s; look for a systemic failure", where)
	default:
		line = fmt.Sprintf("%s: %s in %s", slackEscape(e.Type), test, where)
	}
	if e.URL != "" {
		line += " <" + slackEscape(e.URL) + "|open>"
	}
	return line
}

// slackEscape stops test names from forming links or mentions such as
// <!channel>, and keeps each event on one line.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\n", " ", "\r", " ").Replace(s)
}

// Clip cuts s to n characters and marks the cut.
func Clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
