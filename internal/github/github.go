// Package github reads past workflow runs and their artifacts from the GitHub
// API. It only reads, with the credentials of the person who runs it.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PublicAPI is the address of the API of github.com.
const PublicAPI = "https://api.github.com"

// Client reads one repository. Parallel use is fine.
type Client struct {
	// BaseURL is PublicAPI, or https://HOST/api/v3 of an own GitHub server.
	BaseURL   string
	Repo      string
	Token     string
	UserAgent string
	HTTP      *http.Client
	// Wait pauses before a request is tried again. Tests replace it.
	Wait func(context.Context, time.Duration) error

	mu sync.Mutex
	// sent are the times of the requests to the API in the last minute.
	sent []time.Time
}

// NewClient returns a client for the repository owner/name.
func NewClient(baseURL, repo, token, userAgent string) *Client {
	// By default only two connections to a host stay open for the next request.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = Parallel
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"), Repo: repo, Token: token, UserAgent: userAgent,
		HTTP: &http.Client{
			Transport: tr,
			Timeout:   2 * time.Minute,
			// The address of an artifact is on another host and signed. It
			// must not get the token.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Wait: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// Artifact is a file that a workflow run stored.
type Artifact struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Size      int64     `json:"size_in_bytes"`
	Expired   bool      `json:"expired"`
	CreatedAt time.Time `json:"created_at"`
	Run       struct {
		ID      int64  `json:"id"`
		HeadSHA string `json:"head_sha"`
		// Repository and HeadRepository differ for a pull request from a fork.
		// The second is 0 if the fork is deleted.
		Repository     int64 `json:"repository_id"`
		HeadRepository int64 `json:"head_repository_id"`
	} `json:"workflow_run"`
}

// OfFork reports whether the artifact holds what somebody else's code wrote.
func (a Artifact) OfFork() bool { return a.Run.Repository != a.Run.HeadRepository }

// Run is one attempt of a workflow run.
type Run struct {
	ID         int64     `json:"id"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Attempt    int       `json:"run_attempt"`
	Number     int       `json:"run_number"`
	HeadSHA    string    `json:"head_sha"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
	// StartedAt is when this attempt started, CreatedAt when the first did.
	StartedAt time.Time `json:"run_started_at"`
	HeadRepo  struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
	HeadCommit struct {
		Tree string    `json:"tree_id"`
		Time time.Time `json:"timestamp"`
	} `json:"head_commit"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

// Workflow is the name of the workflow file without its extension. The name
// that the API has can differ in each run.
func (r Run) Workflow() string {
	p, _, _ := strings.Cut(r.Path, "@")
	p = p[strings.LastIndexByte(p, '/')+1:]
	return strings.TrimSuffix(strings.TrimSuffix(p, ".yml"), ".yaml")
}

// OfPullRequest reports whether the run tested a pull request.
func (r Run) OfPullRequest() bool { return strings.HasPrefix(r.Event, "pull_request") }

// Pull is a pull request.
type Pull struct {
	Number    int        `json:"number"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	Head      struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

const (
	perPage = 100
	// Parallel is how many requests run at the same time. GitHub allows 100.
	Parallel = 16
	// perMinute stays below the 900 requests that GitHub allows in a minute.
	perMinute = 800
	// maxPages bounds a listing to 50,000 entries.
	maxPages = 500
)

// Artifacts lists the artifacts stored since then, the newest first.
func (c *Client) Artifacts(ctx context.Context, since time.Time) ([]Artifact, error) {
	seen := map[int64]bool{}
	var out []Artifact
	for first := 1; first <= maxPages; first += Parallel {
		pages := make([][]Artifact, Parallel)
		err := Each(ctx, Parallel, func(ctx context.Context, i int) error {
			var body struct {
				Artifacts []Artifact `json:"artifacts"`
			}
			err := c.get(ctx, fmt.Sprintf("/actions/artifacts?per_page=%d&page=%d", perPage, first+i), &body)
			pages[i] = body.Artifacts
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("list artifacts: %w", err)
		}
		for _, page := range pages {
			fresh := false
			for _, a := range page {
				if a.CreatedAt.Before(since) {
					continue
				}
				fresh = true
				// New artifacts move the others to the next page.
				if !seen[a.ID] {
					seen[a.ID] = true
					out = append(out, a)
				}
			}
			// They are listed by ID, which only roughly follows the time.
			if !fresh || len(page) < perPage {
				return out, nil
			}
		}
	}
	return out, nil
}

// DefaultBranch returns the main branch of the repository.
func (c *Client) DefaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := c.get(ctx, "", &repo)
	return repo.DefaultBranch, err
}

// Run returns the newest attempt of a workflow run.
func (c *Client) Run(ctx context.Context, id int64) (Run, error) {
	var r Run
	err := c.get(ctx, fmt.Sprintf("/actions/runs/%d", id), &r)
	return r, err
}

// Attempt returns attempt n of a workflow run.
func (c *Client) Attempt(ctx context.Context, id int64, n int) (Run, error) {
	var r Run
	err := c.get(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d", id, n), &r)
	return r, err
}

// Pulls lists the pull requests that changed since then.
func (c *Client) Pulls(ctx context.Context, since time.Time) ([]Pull, error) {
	var out []Pull
	for page := 1; page <= maxPages; page++ {
		var pulls []Pull
		if err := c.get(ctx, fmt.Sprintf("/pulls?state=all&sort=updated&direction=desc&per_page=%d&page=%d", perPage, page), &pulls); err != nil {
			return nil, fmt.Errorf("list pull requests: %w", err)
		}
		for _, p := range pulls {
			if p.UpdatedAt.Before(since) {
				return out, nil
			}
			out = append(out, p)
		}
		if len(pulls) < perPage {
			break
		}
	}
	return out, nil
}

// Each calls f for 0 to n-1, at most Parallel at a time, and returns the
// first error.
func Each(ctx context.Context, n int, f func(context.Context, int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, Parallel)
	for i := range n {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := f(ctx, i); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	return context.Cause(ctx)
}

// StatusError is an answer of GitHub other than success.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	switch e.Code {
	case http.StatusUnauthorized:
		return "GitHub does not accept the token"
	case http.StatusNotFound:
		return "GitHub answered 404: the repository does not exist, or the token may not read its Actions"
	}
	return fmt.Sprintf("GitHub answered %d: %s", e.Code, e.Message)
}

const (
	maxTries = 4
	// maxWait is how long to wait for GitHub's request limit. The hourly one
	// can take longer, and nobody expects a command to hang for that.
	maxWait = 2 * time.Minute
	maxBody = 32 << 20
)

func (c *Client) get(ctx context.Context, path string, out any) error {
	resp, err := c.try(ctx, func() (*http.Request, error) { return c.request(ctx, path) })
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return fmt.Errorf("read GitHub's answer: %w", err)
	}
	return nil
}

// pace waits while the requests of the last minute are at the limit.
func (c *Client) pace(ctx context.Context) error {
	for {
		c.mu.Lock()
		now := time.Now()
		for len(c.sent) > 0 && now.Sub(c.sent[0]) >= time.Minute {
			c.sent = c.sent[1:]
		}
		if len(c.sent) < perMinute {
			c.sent = append(c.sent, now)
			c.mu.Unlock()
			return nil
		}
		pause := time.Minute - now.Sub(c.sent[0])
		c.mu.Unlock()
		if err := c.Wait(ctx, pause); err != nil {
			return err
		}
	}
}

func (c *Client) request(ctx context.Context, path string) (*http.Request, error) {
	if err := c.pace(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/repos/"+c.Repo+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", c.UserAgent)
	return req, nil
}

// try sends a request again when the network or GitHub has a problem that
// passes.
func (c *Client) try(ctx context.Context, request func() (*http.Request, error)) (*http.Response, error) {
	for n := 1; ; n++ {
		req, err := request()
		if err != nil {
			return nil, err
		}
		resp, err := c.HTTP.Do(req)
		pause := time.Duration(n*n) * time.Second
		switch {
		case err != nil:
			// The address can hold a signature that gives access.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			err = fmt.Errorf("connect to %s: %w", req.URL.Host, err)
		case resp.StatusCode >= 500:
			err = statusError(resp)
		case limited(resp):
			if pause = limitPause(resp, time.Now()); pause > maxWait {
				resp.Body.Close()
				return nil, fmt.Errorf("GitHub allows no more requests with this token until %s; run the command again then, it goes on where it stopped",
					time.Now().Add(pause).Format("15:04"))
			}
			err = statusError(resp)
		default:
			return resp, nil
		}
		if resp != nil {
			resp.Body.Close()
		}
		if n == maxTries || ctx.Err() != nil {
			return nil, err
		}
		if err := c.Wait(ctx, pause); err != nil {
			return nil, err
		}
	}
}

func limited(resp *http.Response) bool {
	return resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden && (resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0")
}

func limitPause(resp *http.Response, now time.Time) time.Duration {
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		return time.Duration(max(s, 1)) * time.Second
	}
	if s, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return max(time.Unix(s, 0).Sub(now), 0) + time.Second
	}
	return time.Minute
}

func statusError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &body) != nil || body.Message == "" {
		body.Message = http.StatusText(resp.StatusCode)
	}
	return &StatusError{resp.StatusCode, body.Message}
}
