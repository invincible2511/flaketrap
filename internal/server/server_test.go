package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

var now = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

type env struct {
	t      *testing.T
	db     string
	st     *store.Store
	srv    *Server
	ts     *httptest.Server
	ingest string // ingest token for acme/api
	read   string
	admin  string
}

func newEnv(t *testing.T, mod func(*Config)) *env {
	t.Helper()
	ctx := context.Background()
	db := testdb.New(t)
	st, err := store.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := Config{Store: st, Now: func() time.Time { return now }}
	if mod != nil {
		mod(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.costPause = 0 // tests look at the costs right after an upload
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	e := &env{t: t, db: db, st: st, srv: srv, ts: ts}
	e.ingest, _, _ = st.CreateToken(ctx, "ci", store.ScopeIngest, "acme/api", now)
	e.read, _, _ = st.CreateToken(ctx, "ro", store.ScopeRead, "", now)
	e.admin, _, _ = st.CreateToken(ctx, "root", store.ScopeAdmin, "", now)
	return e
}

func (e *env) pending() []int64 {
	e.t.Helper()
	ids, err := e.st.PendingRuns(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return ids
}

// hold takes l as another server would and returns a function that releases it.
func (e *env) hold(l store.Lock) (release func()) {
	e.t.Helper()
	held, done, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- e.st.WithLock(context.Background(), l, func(*store.Store) error {
			close(held)
			<-done
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-ended:
		e.t.Fatalf("lock: %v", err)
	}
	return func() { close(done); <-ended }
}

func (e *env) client(token string) *api.Client {
	return api.NewClient(e.ts.URL, token, "test")
}

func (e *env) do(method, path, token string, body io.Reader, contentType string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

const reportXML = `<testsuite name="s"><testcase classname="pkg" name="TestOK"/>` +
	`<testcase classname="pkg" name="TestFlaky"><failure message="boom">token=ghp_abcdefghijklmnopqrstuvwxyz0123456789</failure></testcase>` +
	`<testcase classname="pkg" name="TestFlaky"/></testsuite>`

func writeReport(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "report.xml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUploadAndSummary(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	file := writeReport(t, reportXML)
	meta := api.UploadMeta{Suite: "api", SHA: "abc", Branch: "main", RunID: "77", Job: "test"}

	res, err := e.client(e.ingest).Upload(ctx, meta, []string{file})
	if err != nil {
		t.Fatal(err)
	}
	if res.Duplicate || res.RunID == 0 || res.Total != 2 || res.Failed != 0 || res.Files != 1 {
		t.Fatalf("upload = %+v", res)
	}
	again, err := e.client(e.ingest).Upload(ctx, meta, []string{file})
	if err != nil || !again.Duplicate || again.RunID != res.RunID {
		t.Fatalf("retry = %+v, %v; want duplicate of run %d", again, err, res.RunID)
	}

	sum, err := e.client(e.ingest).RunSummary(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Run.Repo != "acme/api" || len(sum.Tests) != 1 || sum.Tests[0].Key != "pkg::TestFlaky" || sum.Tests[0].State != "NEW" {
		t.Fatalf("summary = %+v", sum)
	}
	if strings.Contains(sum.Tests[0].Message, "ghp_") {
		t.Fatalf("token not redacted: %q", sum.Tests[0].Message)
	}

	other, _, _ := e.st.CreateToken(ctx, "other", store.ScopeIngest, "acme/web", now)
	if _, err := e.client(other).RunSummary(ctx, res.RunID); !api.IsStatus(err, http.StatusNotFound) {
		t.Fatalf("other repo's ingest token read summary: %v", err)
	}
	meta.Repo = "acme/api"
	if _, err := e.client(other).Upload(ctx, meta, []string{file}); !api.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("upload to another repo: %v", err)
	}
	if _, err := e.client(e.read).Upload(ctx, meta, []string{file}); !api.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("read token uploaded: %v", err)
	}
}

func multipartBody(t *testing.T, meta string, reports ...[]byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if meta != "" {
		_ = mw.WriteField(api.FieldMeta, meta)
	}
	for _, r := range reports {
		w, _ := mw.CreateFormFile(api.FieldReport, "r.xml")
		_, _ = w.Write(r)
	}
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestUploadRefusesBadOwners(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxUploadBytes = 32 << 20 })
	large := `{"a":"` + strings.Repeat("x", api.MaxOwnersBytes) + `"}`
	for name, fields := range map[string][]string{
		"not JSON": {"* @me"}, "not text": {`{"a":["@me"]}`}, "too large": {large}, "too large, compressed": {string(gz([]byte(large)))},
		"cut off": {string(gz([]byte(`{"a":"@me"}`))[:20])}, "twice": {`{"a":"@me"}`, `{"b":"@me"}`},
	} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField(api.FieldMeta, `{"suite":"api"}`)
		for _, owners := range fields {
			_ = mw.WriteField(api.FieldOwners, owners)
		}
		w, _ := mw.CreateFormFile(api.FieldReport, "r.xml")
		_, _ = w.Write([]byte(reportXML))
		_ = mw.Close()
		if resp, text := e.do("POST", "/api/v1/uploads", e.ingest, &buf, mw.FormDataContentType()); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d (%s)", name, resp.StatusCode, text)
		}
	}
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes()
}

func TestUploadRejects(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxUploadBytes = 4 << 10; c.MaxDecompressedBytes = 8 << 10 })
	big := []byte("<testsuite>" + strings.Repeat(`<testcase classname="c" name="n"/>`, 400) + "</testsuite>")
	cases := []struct {
		name   string
		meta   string
		parts  [][]byte
		ctype  string
		status int
	}{
		{"not multipart", "", nil, "application/json", http.StatusUnsupportedMediaType},
		{"no meta", "", [][]byte{[]byte(reportXML)}, "", http.StatusBadRequest},
		{"no suite", `{}`, [][]byte{[]byte(reportXML)}, "", http.StatusBadRequest},
		{"bad meta", `{`, [][]byte{[]byte(reportXML)}, "", http.StatusBadRequest},
		{"no reports", `{"suite":"api"}`, nil, "", http.StatusBadRequest},
		{"tree of a failed git command", `{"suite":"api","tree":"^{tree}"}`, [][]byte{[]byte(reportXML)}, "", http.StatusBadRequest},
		{"unparseable", `{"suite":"api"}`, [][]byte{[]byte("not xml")}, "", http.StatusBadRequest},
		{"too large compressed", `{"suite":"api"}`, [][]byte{big}, "", http.StatusRequestEntityTooLarge},
		{"too large decompressed", `{"suite":"api"}`, [][]byte{gz(big)}, "", http.StatusRequestEntityTooLarge},
		{"nested gzip", `{"suite":"api"}`, [][]byte{gz(gz([]byte(reportXML)))}, "", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body, ctype := multipartBody(t, c.meta, c.parts...)
			if c.ctype != "" {
				ctype = c.ctype
			}
			resp, text := e.do("POST", "/api/v1/uploads", e.ingest, body, ctype)
			if resp.StatusCode != c.status {
				t.Fatalf("status %d (%s), want %d", resp.StatusCode, text, c.status)
			}
		})
	}
}

func TestAuth(t *testing.T) {
	e := newEnv(t, nil)
	for _, c := range []struct {
		token  string
		path   string
		status int
	}{
		{"", "/api/v1/tests", http.StatusUnauthorized},
		{"ft_nope", "/api/v1/tests", http.StatusUnauthorized},
		{e.ingest, "/api/v1/tests", http.StatusForbidden},
		{e.read, "/api/v1/tests", http.StatusOK},
		{e.read, "/api/v1/runs/0/summary", http.StatusBadRequest},
		{e.read, "/api/v1/runs/42/summary", http.StatusNotFound},
		{e.read, "/api/v1/tests/42", http.StatusNotFound},
		{"", "/healthz", http.StatusOK},
		{"", "/metrics", http.StatusOK},
	} {
		resp, body := e.do("GET", c.path, c.token, nil, "")
		if resp.StatusCode != c.status {
			t.Errorf("GET %s with %.6q: %d (%s), want %d", c.path, c.token, resp.StatusCode, body, c.status)
		}
	}
	resp, _ := e.do("GET", "/healthz", "", nil, "")
	if resp.Header.Get("Content-Security-Policy") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("security headers missing")
	}
	toks, _ := e.st.Tokens(context.Background())
	_ = e.st.RevokeToken(context.Background(), toks[1].ID, now)
	if resp, _ := e.do("GET", "/api/v1/tests", e.read, nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", resp.StatusCode)
	}
}

func TestQuarantineEndpoints(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	if _, err := e.client(e.ingest).Upload(ctx, api.UploadMeta{Suite: "api"}, []string{writeReport(t, reportXML)}); err != nil {
		t.Fatal(err)
	}
	req := api.QuarantineRequest{Suite: "api", Key: "pkg::TestFlaky", Reason: "lock race", Owner: "@db", ExpiresAt: now.Add(48 * time.Hour)}
	if err := e.client(e.ingest).AddQuarantine(ctx, req); !api.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("ingest token changed quarantine: %v", err)
	}
	if err := e.client(e.admin).AddQuarantine(ctx, api.QuarantineRequest{Suite: "api", Key: "nope"}); !api.IsStatus(err, http.StatusNotFound) {
		t.Fatalf("unknown test: %v", err)
	}
	if err := e.client(e.admin).AddQuarantine(ctx, api.QuarantineRequest{Suite: "api", Key: "pkg::TestFlaky", ExpiresAt: now.Add(-time.Hour)}); !api.IsStatus(err, http.StatusBadRequest) {
		t.Fatalf("past expiry: %v", err)
	}
	if err := e.client(e.admin).AddQuarantine(ctx, api.QuarantineRequest{Suite: "api", Key: "pkg::TestFlaky", Mode: "nuke"}); !api.IsStatus(err, http.StatusBadRequest) {
		t.Fatalf("bad mode: %v", err)
	}
	if err := e.client(e.admin).AddQuarantine(ctx, req); err != nil {
		t.Fatal(err)
	}
	list, err := e.client(e.ingest).Quarantine(ctx, "", "api")
	if err != nil || len(list) != 1 || list[0].Reason != "lock race" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err := e.client(e.ingest).Quarantine(ctx, "acme/web", "api"); !api.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("ingest token read another repo: %v", err)
	}
	_, yml := e.do("GET", "/api/v1/quarantine?suite=api&format=yaml", e.read, nil, "")
	if !strings.Contains(yml, "key: pkg::TestFlaky") || !strings.Contains(yml, `expires: "2026-12-11"`) {
		t.Fatalf("yaml = %s", yml)
	}
	_, skip := e.do("GET", "/api/v1/quarantine?format=go-skip", e.read, nil, "")
	if strings.TrimSpace(skip) != "go test -skip '^TestFlaky$' pkg" {
		t.Fatalf("go-skip = %q", skip)
	}
	if resp, _ := e.do("GET", "/api/v1/quarantine?format=nunit", e.read, nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown format: %d", resp.StatusCode)
	}
	if err := e.client(e.admin).RemoveQuarantine(ctx, store.TestRef{Suite: "api", Key: "pkg::TestFlaky"}); err != nil {
		t.Fatal(err)
	}
	if err := e.client(e.admin).RemoveQuarantine(ctx, store.TestRef{Suite: "api", Key: "pkg::TestFlaky"}); !api.IsStatus(err, http.StatusNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.RatePerSecond = 0.001; c.Burst = 2 })
	codes := []int{}
	for range 3 {
		resp, _ := e.do("GET", "/api/v1/tests", e.read, nil, "")
		codes = append(codes, resp.StatusCode)
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != http.StatusTooManyRequests {
		t.Fatalf("codes = %v", codes)
	}
	_, m := e.do("GET", "/metrics", "", nil, "")
	if !strings.Contains(m, "flaketrap_rate_limited_total 1") || !strings.Contains(m, `flaketrap_http_responses_total{class="4xx"} 1`) {
		t.Fatalf("metrics:\n%s", m)
	}
}

func TestBackgroundRescore(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	res, err := e.client(e.ingest).Upload(ctx, api.UploadMeta{Suite: "api"}, []string{writeReport(t, reportXML)})
	if err != nil {
		t.Fatal(err)
	}
	if ids := e.pending(); len(ids) != 1 || ids[0] != res.RunID {
		t.Fatalf("pending = %v", ids)
	}
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}
	if ids := e.pending(); len(ids) != 0 {
		t.Fatalf("still pending after scoring: %v", ids)
	}
	tests, err := e.client(e.read).Tests(ctx, "", "api", nil)
	if err != nil || len(tests) != 2 {
		t.Fatalf("tests = %+v, %v", tests, err)
	}
	if err := e.srv.fullRescore(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestUILogin(t *testing.T) {
	e := newEnv(t, nil)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}

	resp, err := c.Get(e.ts.URL + "/tests/1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/login" || resp.Request.URL.Query().Get("next") != "/tests/1" {
		t.Fatalf("not redirected to login: %s", resp.Request.URL)
	}

	post := func(token, next, origin string) *http.Response {
		req, _ := http.NewRequest("POST", e.ts.URL+"/login", strings.NewReader(url.Values{"token": {token}, "next": {next}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := post(e.ingest, "/", ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ingest token signed in: %d", r.StatusCode)
	}
	if r := post(e.read, "/", "https://evil.example"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site login: %d", r.StatusCode)
	}
	if r := post(e.read, "//evil.example/x", e.ts.URL); r.StatusCode != http.StatusOK || r.Request.URL.Host != strings.TrimPrefix(e.ts.URL, "http://") || r.Request.URL.Path != "/" {
		t.Fatalf("open redirect: %d %s", r.StatusCode, r.Request.URL)
	}
	u, _ := url.Parse(e.ts.URL)
	cookies := jar.Cookies(u)
	if len(cookies) != 1 || cookies[0].Name != cookieName {
		t.Fatalf("cookies = %v", cookies)
	}

	if _, err := e.client(e.ingest).Upload(context.Background(), api.UploadMeta{Suite: "api"}, []string{writeReport(t, reportXML)}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/": `href="/runs/1"`, "/?state=all": "TestFlaky", "/runs/1": "TestFlaky", "/tests/1": "pkg::"} {
		resp, err := c.Get(e.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Fatalf("GET %s: %d\n%s", path, resp.StatusCode, b)
		}
		if strings.Contains(string(b), "ghp_") {
			t.Fatalf("GET %s shows an unredacted token", path)
		}
	}
	if resp, _ := c.Get(e.ts.URL + "/?state=bogus"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad state: %d", resp.StatusCode)
	}
	if resp, _ := c.Get(e.ts.URL + "/static/style.css"); resp.StatusCode != 200 {
		t.Fatalf("css: %d", resp.StatusCode)
	}
}

func TestOpenUI(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.OpenUI = true })
	resp, body := e.do("GET", "/", "", nil, "")
	if resp.StatusCode != 200 || !strings.Contains(body, "No tests match") {
		t.Fatalf("open UI: %d", resp.StatusCode)
	}
	if resp, _ := e.do("GET", "/api/v1/tests", "", nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("OpenUI must not open the API")
	}
}

func TestTestsEndpointJSON(t *testing.T) {
	e := newEnv(t, nil)
	if resp, _ := e.do("GET", "/api/v1/tests?state=bogus", e.read, nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad state: %d", resp.StatusCode)
	}
	_, body := e.do("GET", "/api/v1/runs", e.read, nil, "")
	var runs struct {
		Runs []store.RunInfo `json:"runs"`
	}
	if err := json.Unmarshal([]byte(body), &runs); err != nil || runs.Runs == nil {
		t.Fatalf("runs = %s, %v", body, err)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/tests/1?x=y":          "/tests/1?x=y",
		"":                      "/",
		"//evil.example":        "/",
		`/\evil.example`:        "/",
		`/./\evil.example`:      "/",
		"/%5Cevil.example":      "/",
		"/%09/evil.example":     "/",
		"/\t/evil.example":      "/",
		"https://evil.example/": "/",
		"tests/1":               "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUploadLimitsCoverTheWholeUpload(t *testing.T) {
	e := newEnv(t, nil)
	var reports [][]byte
	for i := range 3 {
		reports = append(reports, []byte(fmt.Sprintf(`<testsuite><testcase classname="c" name="t%d"/></testsuite>`, i)))
	}
	body, ctype := multipartBody(t, `{"suite":"api"}`, reports...)
	if resp, text := e.do("POST", "/api/v1/uploads", e.ingest, body, ctype); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("small upload: %d %s", resp.StatusCode, text)
	}
	old := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339)
	body, ctype = multipartBody(t, `{"suite":"api","started_at":"`+old+`"}`, []byte(reportXML))
	if resp, _ := e.do("POST", "/api/v1/uploads", e.ingest, body, ctype); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("run older than retention: %d", resp.StatusCode)
	}
	future := now.Add(90 * time.Second).Format(time.RFC3339)
	body, ctype = multipartBody(t, `{"suite":"api","sha":"f","started_at":"`+future+`"}`, []byte(reportXML))
	resp, text := e.do("POST", "/api/v1/uploads", e.ingest, body, ctype)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("future run: %d %s", resp.StatusCode, text)
	}
	runs, _ := e.st.Runs(context.Background(), store.RunFilter{Limit: 1})
	if len(runs) != 1 || !runs[0].StartedAt.Equal(now) {
		t.Fatalf("future start time kept: %+v", runs)
	}
}

func TestUploadCaseLimitAcrossReports(t *testing.T) {
	e := newEnv(t, nil)
	// Each report is under the 200k-case limit; together they are over it.
	report := func(prefix string) []byte {
		var b strings.Builder
		b.WriteString("<testsuite>")
		for i := range 120_000 {
			fmt.Fprintf(&b, `<testcase classname="c" name="%s%d"/>`, prefix, i)
		}
		b.WriteString("</testsuite>")
		return gz([]byte(b.String()))
	}
	body, ctype := multipartBody(t, `{"suite":"api"}`, report("a"), report("b"))
	if resp, text := e.do("POST", "/api/v1/uploads", e.admin, body, ctype); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d (%s), want 413", resp.StatusCode, text)
	}
}

func TestQuarantineListRefusesAmbiguousSuite(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	other, _, _ := e.st.CreateToken(ctx, "web", store.ScopeIngest, "acme/web", now)
	for _, tok := range []string{e.ingest, other} {
		if _, err := e.client(tok).Upload(ctx, api.UploadMeta{Suite: "api"}, []string{writeReport(t, reportXML)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.client(e.read).Quarantine(ctx, "", "api"); !api.IsStatus(err, http.StatusBadRequest) {
		t.Fatalf("merged two repositories' quarantine: %v", err)
	}
	if _, err := e.client(e.read).Quarantine(ctx, "acme/web", "api"); err != nil {
		t.Fatal(err)
	}
}

func TestSetupStaysInTheRepositoryOfTheToken(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	other, _, _ := e.st.CreateToken(ctx, "web", store.ScopeIngest, "acme/web", now)
	if _, err := e.client(e.ingest).Upload(ctx, api.UploadMeta{Suite: "api", RunID: "77"}, []string{writeReport(t, reportXML)}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, token string
		allowed     bool
	}{{"its own", e.ingest, true}, {"read", e.read, true}, {"another", other, false}} {
		runs, err := e.client(c.token).CIRuns(ctx, "acme/api")
		if c.allowed != (err == nil && len(runs) == 1) || !c.allowed && !api.IsStatus(err, http.StatusForbidden) {
			t.Errorf("%s: CI runs %+v, %v", c.name, runs, err)
		}
		s, err := e.client(c.token).Setup(ctx, "acme/api")
		if err != nil || c.allowed != (len(s.Suites) == 1) {
			t.Errorf("%s: setup %+v, %v", c.name, s, err)
		}
	}
}

func TestUploadReruns(t *testing.T) {
	e := newEnv(t, nil)
	suite := func(cases string) string { return "<testsuite>" + cases + "</testsuite>" }
	failed := `<testcase classname="pkg" name="TestA"><failure>timeout</failure></testcase>`
	upload := func(parts ...[2]string) (*http.Response, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField(api.FieldMeta, `{"suite":"api"}`)
		for _, p := range parts {
			w, _ := mw.CreateFormFile(p[0], "r.xml")
			_, _ = w.Write([]byte(p[1]))
		}
		_ = mw.Close()
		return e.do("POST", "/api/v1/uploads", e.ingest, &buf, mw.FormDataContentType())
	}
	// The order of the fields does not matter, only their numbers do.
	resp, body := upload(
		[2]string{"rerun-2", suite(`<testcase classname="pkg" name="TestA"/>`)},
		[2]string{"rerun-1", suite(failed)},
		[2]string{"report", suite(failed + `<testcase classname="pkg" name="TestOK"/>`)})
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(strings.Join(strings.Fields(body), ""), `"total":2,"failed":0`) {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	for _, field := range []string{"rerun-0", "rerun-11", "rerun-x", "rerun-"} {
		if resp, body := upload([2]string{"report", suite(failed)}, [2]string{field, suite(failed)}); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d %s", field, resp.StatusCode, body)
		}
	}
	if resp, body := upload([2]string{"rerun-1", suite(failed)}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("only a rerun: %d %s", resp.StatusCode, body)
	}
}

func TestUploadsWithOneTreeAreOneCommit(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	for i, body := range []string{`<failure message="boom"/>`, ``} {
		file := writeReport(t, `<testsuite name="s"><testcase classname="pkg" name="TestA">`+body+`</testcase></testsuite>`)
		meta := api.UploadMeta{Suite: "api", SHA: "sha" + itoa(int64(i)), Tree: strings.Repeat("a", 40), Branch: "main", StartedAt: now.Add(-time.Hour)}
		if _, err := e.client(e.ingest).Upload(ctx, meta, []string{file}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.scorePending(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := e.st.Statuses(ctx, store.Filter{}, time.Now())
	if err != nil || len(rows) != 1 || rows[0].Commits != 1 || rows[0].MixedCommits != 1 {
		t.Fatalf("statuses = %+v, %v; want one mixed commit", rows, err)
	}
}

func TestCostsPauseOnABusyServer(t *testing.T) {
	e, ctx := newEnv(t, nil), context.Background()
	builds := func(sha string) int {
		t.Helper()
		if sha != "" {
			if _, err := e.st.Ingest(ctx, store.Run{Repo: "acme/api", Suite: "api", SHA: sha, StartedAt: now, IdemKey: sha},
				[]junit.Result{{Key: "a", Name: "a", Outcome: junit.Passed, Attempts: 1}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.srv.scorePending(ctx); err != nil {
			t.Fatal(err)
		}
		if ids := e.pending(); len(ids) > 0 {
			t.Errorf("runs %v wait to be scored", ids)
		}
		c, err := e.st.Costs(ctx, "", "", now)
		if err != nil {
			t.Fatal(err)
		}
		return c.Builds
	}

	e.srv.costPause = 1e6
	if n := builds("s1"); n != 1 {
		t.Errorf("%d builds after the first upload, want 1", n)
	}
	if n := builds("s2"); n != 1 {
		t.Errorf("%d builds during the pause, want 1", n)
	}
	e.srv.costsAfter = time.Time{}
	if n := builds(""); n != 2 {
		t.Errorf("%d builds after the pause without another upload, want 2", n)
	}
	builds("s3")
	if err := e.srv.fullRescore(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := builds(""); n != 3 || len(e.srv.notCounted) > 0 {
		t.Errorf("%d builds after a full rescore, %d runs wait; want 3 and none", n, len(e.srv.notCounted))
	}
}
