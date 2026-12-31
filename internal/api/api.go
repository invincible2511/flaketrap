// Package api holds the HTTP wire types shared by the server and the CLI,
// and a client for the server.
package api

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/repro"
	"github.com/invincible2511/flaketrap/internal/store"
)

// Upload form field names.
const (
	FieldMeta   = "meta"
	FieldReport = "report"
	// FieldRerun, followed by a number from 1 to MaxReruns, holds the reports
	// of running the failed tests again.
	FieldRerun = "rerun-"
	// FieldOwners holds UploadMeta.Owners as JSON, which may be compressed
	// with gzip.
	FieldOwners = "owners"
)

// MaxOwnersBytes bounds FieldOwners, before compression.
const MaxOwnersBytes = 8 << 20

// MaxReruns is how often one upload may have run the failed tests again.
const MaxReruns = 10

// UploadMeta describes the CI run an upload came from.
type UploadMeta struct {
	Repo    string `json:"repo,omitempty"`
	Suite   string `json:"suite"`
	Variant string `json:"variant,omitempty"`
	SHA     string `json:"sha,omitempty"`
	// Tree is the git tree of SHA. Commits with the same files share it.
	Tree       string    `json:"tree,omitempty"`
	Branch     string    `json:"branch,omitempty"`
	PR         int       `json:"pr,omitempty"`
	RunID      string    `json:"run_id,omitempty"`
	Job        string    `json:"job,omitempty"`
	Attempt    int       `json:"attempt,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	CommitTime time.Time `json:"commit_time,omitzero"`
	Cancelled  bool      `json:"cancelled,omitempty"`
	// DurationMS is how long the tests took with all reruns, if measured. It
	// is not part of IdemKey, because a repeated upload may differ in it.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Owners says who owns the tests that failed, by test key. "" means that
	// a test has no owner; one that is left out keeps the owner it had. It is
	// sent as a field of its own, because it can be larger than the rest.
	Owners map[string]string `json:"-"`
}

var treeID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// ValidTree reports whether s is a full git object ID. A wrong tree that many
// commits share would make them look like one.
func ValidTree(s string) bool { return treeID.MatchString(s) }

// IdemKey identifies one upload: its CI coordinates plus the SHA-256 of
// every report. The contents are always part of it because a CI job name is
// shared by every matrix leg and shard of that job. The CLI and the server
// use the same key, so a local database keeps deduplicating old uploads.
func IdemKey(m UploadMeta, reportSums []string) string {
	sums := slices.Clone(reportSums)
	slices.Sort(sums)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%d\x1f%s\x1f%s\x1f%d\x1f%s",
		m.Repo, m.Suite, m.Variant, m.RunID, m.Job, m.Attempt, m.SHA, m.Branch, m.PR, strings.Join(sums, ","))
	return hex.EncodeToString(h.Sum(nil))
}

// UploadResponse is returned with 202 Accepted: the run is stored and will
// be scored by the next rescore.
type UploadResponse struct {
	RunID         int64 `json:"run_id"`
	Duplicate     bool  `json:"duplicate"`
	Files         int   `json:"files"`
	Skipped       int   `json:"skipped,omitempty"`
	Total         int   `json:"total"`
	Failed        int   `json:"failed"`
	InfraExcluded bool  `json:"infra_excluded,omitempty"`
}

// QuarantineRequest adds a test to quarantine.
type QuarantineRequest struct {
	Repo      string    `json:"repo,omitempty"`
	Suite     string    `json:"suite"`
	Key       string    `json:"key"`
	Mode      string    `json:"mode,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Owner     string    `json:"owner,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// QuarantineList is the body of GET quarantine.
type QuarantineList struct {
	Tests []store.QuarantineEntry `json:"tests"`
}

// Setup is the body of GET setup.
type Setup struct {
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	// Scope and TokenRepo describe the token of the request. TokenRepo is
	// empty unless the token is for one repository.
	Scope     string `json:"scope"`
	TokenRepo string `json:"token_repo,omitempty"`
	// Suites are those of the repository that was asked for.
	Suites []store.SuiteHealth `json:"suites"`
}

// CIRunList is the body of GET ci-runs.
type CIRunList struct {
	Runs []store.CIRun `json:"runs"`
}

// TestList is the body of GET tests.
type TestList struct {
	Tests []store.TestStatus `json:"tests"`
	// Total counts the matches on all pages. Older servers do not send it.
	Total int `json:"total"`
}

// TestDetail is the body of GET tests/{id}.
type TestDetail struct {
	store.TestDetail
	// Reproduce says how to make the test fail again, if that is known.
	Reproduce *repro.Plan `json:"reproduce,omitempty"`
}

// ErrorList is the body of GET errors.
type ErrorList struct {
	Errors []store.SharedError `json:"errors"`
}

// Trends is the body of GET trends. Days without data are left out.
type Trends struct {
	Days []Day `json:"days"`
}

// Day is what flaky tests cost on one day (UTC).
type Day struct {
	Date string `json:"date"`
	// FlakyTests is the number of FLAKY tests at the end of the day, or null
	// if nobody counted them.
	FlakyTests *int `json:"flaky_tests"`
	store.CostSummary
}

// Error is the body of every error response.
type Error struct {
	Error string `json:"error"`
}

// StatusError is a non-2xx answer from the server.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("server answered %d: %s", e.Code, e.Message)
}

// Client talks to a flaketrap server.
type Client struct {
	BaseURL   string
	Token     string
	HTTP      *http.Client
	UserAgent string
	// UploadRetries are the pauses before an upload is tried again.
	UploadRetries []time.Duration
}

// NewClient returns a client. Requests time out after 60 seconds, uploads
// after UploadTimeout because the server parses the reports before
// answering.
func NewClient(baseURL, token, userAgent string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Token:     token,
		HTTP:      &http.Client{},
		UserAgent: userAgent,

		UploadRetries: []time.Duration{2 * time.Second, 8 * time.Second},
	}
}

// Request and upload timeouts.
const (
	RequestTimeout = time.Minute
	UploadTimeout  = 10 * time.Minute
)

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, contentType string, out any) error {
	timeout := RequestTimeout
	if method == http.MethodPost && path == "/api/v1/uploads" {
		timeout = UploadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("api: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e Error
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			e.Error = strings.TrimSpace(string(b))
		}
		return &StatusError{Code: resp.StatusCode, Message: e.Error}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("api: decode %s %s: %w", method, path, err)
	}
	return nil
}

// Setup asks how the server sees a repository and the token.
func (c *Client) Setup(ctx context.Context, repo string) (Setup, error) {
	var out Setup
	err := c.do(ctx, http.MethodGet, "/api/v1/setup?repo="+url.QueryEscape(repo), nil, "", &out)
	return out, err
}

// CIRuns lists what the CI runs of a repository have uploaded.
func (c *Client) CIRuns(ctx context.Context, repo string) ([]store.CIRun, error) {
	var out CIRunList
	err := c.do(ctx, http.MethodGet, "/api/v1/ci-runs?repo="+url.QueryEscape(repo), nil, "", &out)
	return out.Runs, err
}

// Upload sends report files, each gzip-compressed, with the run metadata.
// It tries again when the server is busy or the connection fails: a lost
// upload is lost history, and the server ignores one it already has.
func (c *Client) Upload(ctx context.Context, meta UploadMeta, files []string, reruns ...[]string) (UploadResponse, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mj, err := json.Marshal(meta)
	if err != nil {
		return UploadResponse{}, fmt.Errorf("api: encode meta: %w", err)
	}
	if err := mw.WriteField(FieldMeta, string(mj)); err != nil {
		return UploadResponse{}, fmt.Errorf("api: %w", err)
	}
	if len(meta.Owners) > 0 {
		b, err := json.Marshal(meta.Owners)
		if err != nil {
			return UploadResponse{}, fmt.Errorf("api: encode owners: %w", err)
		}
		// Owners are not worth losing the upload for.
		if len(b) <= MaxOwnersBytes {
			part, err := mw.CreateFormField(FieldOwners)
			if err != nil {
				return UploadResponse{}, fmt.Errorf("api: %w", err)
			}
			zw := gzip.NewWriter(part)
			if _, err := zw.Write(b); err != nil {
				return UploadResponse{}, fmt.Errorf("api: compress owners: %w", err)
			}
			if err := zw.Close(); err != nil {
				return UploadResponse{}, fmt.Errorf("api: compress owners: %w", err)
			}
		}
	}
	for _, f := range files {
		if err := addReport(mw, FieldReport, f); err != nil {
			return UploadResponse{}, err
		}
	}
	for i, files := range reruns {
		for _, f := range files {
			if err := addReport(mw, FieldRerun+strconv.Itoa(i+1), f); err != nil {
				return UploadResponse{}, err
			}
		}
	}
	if err := mw.Close(); err != nil {
		return UploadResponse{}, fmt.Errorf("api: %w", err)
	}
	var out UploadResponse
	for try := 0; ; try++ {
		err = c.do(ctx, http.MethodPost, "/api/v1/uploads", bytes.NewReader(buf.Bytes()), mw.FormDataContentType(), &out)
		var se *StatusError
		final := errors.As(err, &se) && se.Code != http.StatusServiceUnavailable && se.Code != http.StatusTooManyRequests
		if err == nil || final || try == len(c.UploadRetries) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(c.UploadRetries[try]):
		}
	}
}

func addReport(mw *multipart.Writer, field, path string) error {
	in, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("api: open report: %w", err)
	}
	defer in.Close()
	part, err := mw.CreateFormFile(field, filepath.Base(path)+".gz")
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	// No name or mtime in the gzip header, so the same report always
	// compresses to the same bytes and a retried upload stays a duplicate.
	zw := gzip.NewWriter(part)
	if _, err := io.Copy(zw, in); err != nil {
		return fmt.Errorf("api: compress %s: %w", path, err)
	}
	return zw.Close()
}

// Quarantine lists the active quarantine entries of a suite.
func (c *Client) Quarantine(ctx context.Context, repo, suite string) ([]store.QuarantineEntry, error) {
	q := url.Values{}
	setIf(q, "repo", repo)
	setIf(q, "suite", suite)
	var out QuarantineList
	err := c.do(ctx, http.MethodGet, "/api/v1/quarantine?"+q.Encode(), nil, "", &out)
	return out.Tests, err
}

// AddQuarantine quarantines one test. It needs an admin token.
func (c *Client) AddQuarantine(ctx context.Context, req QuarantineRequest) error {
	b, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	return c.do(ctx, http.MethodPost, "/api/v1/quarantine", bytes.NewReader(b), "application/json", nil)
}

// RemoveQuarantine takes one test out of quarantine. It needs an admin
// token.
func (c *Client) RemoveQuarantine(ctx context.Context, ref store.TestRef) error {
	q := url.Values{}
	setIf(q, "repo", ref.Repo)
	q.Set("suite", ref.Suite)
	q.Set("key", ref.Key)
	return c.do(ctx, http.MethodDelete, "/api/v1/quarantine?"+q.Encode(), nil, "", nil)
}

// RunSummary returns a run and its failing tests.
func (c *Client) RunSummary(ctx context.Context, runID int64) (store.RunSummary, error) {
	var out store.RunSummary
	err := c.do(ctx, http.MethodGet, "/api/v1/runs/"+strconv.FormatInt(runID, 10)+"/summary", nil, "", &out)
	return out, err
}

// Tests lists test statuses, those that broke the most builds first. An empty
// states list means all states.
func (c *Client) Tests(ctx context.Context, repo, suite string, states []string) ([]store.TestStatus, error) {
	q := url.Values{}
	setIf(q, "repo", repo)
	setIf(q, "suite", suite)
	setIf(q, "state", strings.Join(states, ","))
	q.Set("limit", "5000")
	// By name, because the costs can change between two pages.
	q.Set("sort", string(store.SortName))
	type row struct {
		id           int64
		key, variant string
	}
	seen := map[row]bool{}
	read := 0
	var all []store.TestStatus
	for {
		var page TestList
		if err := c.do(ctx, http.MethodGet, "/api/v1/tests?"+q.Encode(), nil, "", &page); err != nil {
			return nil, err
		}
		for _, t := range page.Tests {
			if k := (row{t.TestID, t.Key, t.Variant}); !seen[k] {
				seen[k] = true
				all = append(all, t)
			}
		}
		read += len(page.Tests)
		if len(page.Tests) == 0 || read >= page.Total {
			break
		}
		q.Set("offset", strconv.Itoa(read))
	}
	slices.SortStableFunc(all, func(a, b store.TestStatus) int {
		var x, y store.Cost
		if a.Cost != nil {
			x = *a.Cost
		}
		if b.Cost != nil {
			y = *b.Cost
		}
		return cmp.Or(cmp.Compare(y.BuildsBroken, x.BuildsBroken), cmp.Compare(y.LostMS, x.LostMS), cmp.Compare(b.Rank, a.Rank), cmp.Compare(b.Status.Score, a.Status.Score))
	})
	return all, nil
}

func setIf(q url.Values, k, v string) {
	if v != "" {
		q.Set(k, v)
	}
}

// IsStatus reports whether err is a server answer with the given code.
func IsStatus(err error, code int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == code
}
