package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/store"
)

const reportXML = `<testsuite name="s"><testcase classname="pkg" name="TestOK"/>` +
	`<testcase classname="pkg" name="TestFlaky"><failure message="boom">token=ghp_abcdefghijklmnopqrstuvwxyz0123456789</failure></testcase>` +
	`<testcase classname="pkg" name="TestFlaky"/></testsuite>`

// uploadCapture implements POST /api/v1/uploads: validates multipart and counts
// duplicates of (meta, report bytes) pairs.
type uploadCapture struct {
	t       *testing.T
	seen    map[string]int
	reqs    []*http.Request
	metas   []UploadMeta
	reports [][][]byte
}

func (c *uploadCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.t.Helper()
	if r.URL.Path != "/api/v1/uploads" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	c.reqs = append(c.reqs, r)
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "multipart/form-data; boundary=") {
		http.Error(w, "not multipart", http.StatusBadRequest)
		return
	}
	mr := multipart.NewReader(r.Body, strings.TrimPrefix(ct, "multipart/form-data; boundary="))
	var meta UploadMeta
	var reports [][]byte
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			c.t.Errorf("next part: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		b, err := io.ReadAll(p)
		if err != nil {
			c.t.Errorf("read part: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		if p.FormName() == FieldMeta {
			if err := json.Unmarshal(b, &meta); err != nil {
				c.t.Errorf("meta json: %v", err)
				http.Error(w, "bad meta", http.StatusBadRequest)
				return
			}
		} else if p.FormName() == FieldReport {
			reports = append(reports, b)
		}
	}
	key := func() string {
		mb, _ := json.Marshal(meta)
		return fmt.Sprintf("%x-%x", mb, reports)
	}()
	n := c.seen[key]
	c.seen[key] = n + 1
	c.metas = append(c.metas, meta)
	c.reports = append(c.reports, reports)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(UploadResponse{RunID: 42, Duplicate: n > 0, Files: len(reports), Total: 2, Failed: 0})
}

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func gzipBytes(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes()
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func freshClient(t *testing.T, baseURL, token, userAgent string) *Client {
	t.Helper()
	return NewClient(baseURL, token, userAgent)
}

func TestUploadSendsMultipartAndDeterministicGzip(t *testing.T) {
	capt := &uploadCapture{t: t, seen: map[string]int{}}
	srv := httptest.NewServer(capt)
	defer srv.Close()
	c := freshClient(t, srv.URL, "tok", "flaketrap/1")

	f1 := writeTemp(t, "rep1.xml", reportXML)
	defer os.Remove(f1)
	f2 := writeTemp(t, "rep2.xml", reportXML)
	defer os.Remove(f2)

	meta := UploadMeta{Suite: "api", SHA: "abc", Branch: "main", RunID: "77"}
	res, err := c.Upload(context.Background(), meta, []string{f1})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if res.RunID != 42 || res.Duplicate || res.Files != 1 || res.Total != 2 {
		t.Fatalf("upload = %+v", res)
	}
	if len(capt.reqs) != 1 || capt.reqs[0].Header.Get("Authorization") != "Bearer tok" {
		t.Fatalf("auth header = %q", capt.reqs[0].Header.Get("Authorization"))
	}
	if capt.reqs[0].Header.Get("User-Agent") != "flaketrap/1" {
		t.Fatalf("user-agent = %q", capt.reqs[0].Header.Get("User-Agent"))
	}
	if len(capt.reports[0]) != 1 {
		t.Fatalf("want 1 report part, got %d", len(capt.reports[0]))
	}
	if !bytesEqual(capt.reports[0][0], gzipBytes([]byte(reportXML))) {
		t.Fatalf("report part is not gzip(report)")
	}

	// Same file again -> duplicate, byte-identical gzip part.
	res2, err := c.Upload(context.Background(), meta, []string{f1})
	if err != nil || !res2.Duplicate || res2.RunID != 42 {
		t.Fatalf("retry = %+v, %v", res2, err)
	}
	if len(capt.reports) != 2 || !bytesEqual(capt.reports[1][0], capt.reports[0][0]) {
		t.Fatalf("gzip not deterministic: %x vs %x", capt.reports[0][0], capt.reports[1][0])
	}

	// Two distinct files -> two report parts, both deterministically gzipped.
	res3, err := c.Upload(context.Background(), meta, []string{f1, f2})
	if err != nil || res3.Files != 2 {
		t.Fatalf("two files = %+v, %v", res3, err)
	}
	if got := len(capt.reports[len(capt.reports)-1]); got != 2 {
		t.Fatalf("want 2 report parts, got %d", got)
	}
}

func TestUploadMissingReportErrorsBeforeRequest(t *testing.T) {
	capt := &uploadCapture{t: t, seen: map[string]int{}}
	srv := httptest.NewServer(capt)
	defer srv.Close()
	c := freshClient(t, srv.URL, "", "")
	_, err := c.Upload(context.Background(), UploadMeta{Suite: "api"}, []string{filepath.Join(t.TempDir(), "nope.xml")})
	if err == nil {
		t.Fatal("expected error for missing report")
	}
	if len(capt.reqs) != 0 {
		t.Fatalf("server saw %d requests, want 0", len(capt.reqs))
	}
	if !strings.Contains(err.Error(), "open report") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// authCapture records headers and answers 200 JSON to everything.
type authCapture struct {
	t    *testing.T
	auth []string
	ua   []string
}

func (c *authCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.t.Helper()
	c.auth = append(c.auth, r.Header.Get("Authorization"))
	c.ua = append(c.ua, r.Header.Get("User-Agent"))
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"tests":null}`)
}

func TestHeaders(t *testing.T) {
	capt := &authCapture{t: t}
	srv := httptest.NewServer(capt)
	defer srv.Close()

	tok := freshClient(t, srv.URL, "tok-1", "UA-1")
	_, _ = tok.Tests(context.Background(), "", "suite", nil)
	_, _ = tok.Quarantine(context.Background(), "", "suite")

	notok := freshClient(t, srv.URL, "", "UA-1")
	_, _ = notok.Tests(context.Background(), "", "suite", nil)

	noUA := freshClient(t, srv.URL, "tok-1", "")
	_, _ = noUA.Tests(context.Background(), "", "suite", nil)

	if got := capt.auth; len(got) != 4 || got[0] != "Bearer tok-1" || got[1] != "Bearer tok-1" || got[2] != "" || got[3] != "Bearer tok-1" {
		t.Fatalf("auth = %v", got)
	}
	if got := capt.ua; len(got) != 4 || got[0] != "UA-1" || got[1] != "UA-1" || got[2] != "UA-1" {
		t.Fatalf("ua = %v", got)
	}
}

func TestStatusErrorJSONAndPlain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error":"kaboom"}`)
	}))
	defer srv.Close()
	c := freshClient(t, srv.URL, "", "")
	_, err := c.Tests(context.Background(), "", "", nil)
	if err == nil {
		t.Fatal("expected error")
	}
	se, ok := err.(*StatusError)
	if !ok || se.Code != http.StatusInternalServerError || se.Message != "kaboom" {
		t.Fatalf("status error = %+v, %v", se, ok)
	}
	if !IsStatus(err, http.StatusInternalServerError) || IsStatus(err, http.StatusBadGateway) {
		t.Fatalf("is status mismatch")
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "  service down  ")
	}))
	defer plain.Close()
	cp := freshClient(t, plain.URL, "", "")
	_, err = cp.Tests(context.Background(), "", "", nil)
	se2, ok := err.(*StatusError)
	if !ok || se2.Code != http.StatusServiceUnavailable || se2.Message != "service down" {
		t.Fatalf("plain status error = %+v, %v", se2, ok)
	}
}

func TestIsStatus(t *testing.T) {
	se := &StatusError{Code: 404}
	if !IsStatus(se, 404) || IsStatus(se, 500) {
		t.Fatal("isStatus match wrong")
	}
	if IsStatus(errors.New("nope"), 404) {
		t.Fatal("non status error matched")
	}
}

func TestQuarantinePathAndQuery(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"tests":[]}`)
	}))
	defer srv.Close()
	c := freshClient(t, srv.URL, "", "")
	if _, err := c.Quarantine(context.Background(), "", "api"); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/api/v1/quarantine" || got.URL.RawQuery != "suite=api" {
		t.Fatalf("quarantine = %s %s", got.URL.Path, got.URL.RawQuery)
	}
	if _, err := c.Quarantine(context.Background(), "acme/api", "api"); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/api/v1/quarantine" || got.URL.RawQuery != "repo=acme%2Fapi&suite=api" {
		t.Fatalf("quarantine with repo = %s %s", got.URL.Path, got.URL.RawQuery)
	}
}

func TestRemoveQuarantine(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := freshClient(t, srv.URL, "tok", "")
	err := c.RemoveQuarantine(context.Background(), store.TestRef{Repo: "acme/api", Suite: "api", Key: "pkg::Test"})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Method != http.MethodDelete || got.URL.Path != "/api/v1/quarantine" ||
		!strings.Contains(got.URL.RawQuery, "repo=acme%2Fapi") || !strings.Contains(got.URL.RawQuery, "suite=api") ||
		!strings.Contains(got.URL.RawQuery, "key=pkg%3A%3ATest") {
		t.Fatalf("remove = %s %s %s", got.Method, got.URL.Path, got.URL.RawQuery)
	}
}

func TestRunSummaryPath(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"run":{"id":42},"tests":[]}`)
	}))
	defer srv.Close()
	c := freshClient(t, srv.URL, "", "")
	sum, err := c.RunSummary(context.Background(), 42)
	if err != nil || sum.Run.ID != 42 {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	if got.URL.Path != "/api/v1/runs/42/summary" {
		t.Fatalf("run summary path = %s", got.URL.Path)
	}
}

func TestTestsQueryStrings(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"tests":[]}`)
	}))
	defer srv.Close()
	c := freshClient(t, srv.URL, "tok", "")

	if _, err := c.Tests(context.Background(), "acme/api", "api", nil); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/api/v1/tests" || got.URL.RawQuery != "limit=5000&repo=acme%2Fapi&sort=name&suite=api" {
		t.Fatalf("tests empty states = %s %s", got.URL.Path, got.URL.RawQuery)
	}
	if _, err := c.Tests(context.Background(), "", "api", []string{"new", "retried"}); err != nil {
		t.Fatal(err)
	}
	if got.URL.RawQuery != "limit=5000&sort=name&state=new%2Cretried&suite=api" {
		t.Fatalf("tests states = %s", got.URL.RawQuery)
	}
}

func TestTestsReadsAllPages(t *testing.T) {
	for name, total := range map[string]string{"with total": `,"total":5`, "older server": ""} {
		var offsets []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offsets = append(offsets, r.URL.Query().Get("offset"))
			w.Header().Set("Content-Type", "application/json")
			// b moved to the second page between the two requests.
			rows := []string{`{"key":"a"},{"key":"b","builds_broken":1}`, `{"key":"b","builds_broken":1},{"key":"c","builds_broken":7}`, `{"key":"d"}`}[len(offsets)-1]
			fmt.Fprint(w, `{"tests":[`+rows+`]`+total+`}`)
		}))
		rows, err := freshClient(t, srv.URL, "tok", "").Tests(context.Background(), "", "", nil)
		srv.Close()
		wantRows, wantOffsets := "cbad", []string{"", "2", "4"}
		if total == "" {
			wantRows, wantOffsets = "ba", []string{""}
		}
		var got string
		for _, r := range rows {
			got += r.Key
		}
		if err != nil || got != wantRows || !slices.Equal(offsets, wantOffsets) {
			t.Errorf("%s: %q, offsets %q, %v", name, got, offsets, err)
		}
	}
}

func TestIdemKey(t *testing.T) {
	m := UploadMeta{Repo: "o/r", Suite: "api", RunID: "1", Job: "test"}
	a := IdemKey(m, []string{"aa", "bb"})
	if a != IdemKey(m, []string{"bb", "aa"}) {
		t.Fatal("report order changed the key")
	}
	if a == IdemKey(m, []string{"aa", "bc"}) {
		t.Fatal("report contents did not change the key")
	}
	m.Variant = "linux"
	if a == IdemKey(m, []string{"aa", "bb"}) {
		t.Fatal("variant did not change the key")
	}
}

func TestUploadRetries(t *testing.T) {
	for _, c := range []struct {
		name  string
		codes []int
		calls int
		ok    bool
	}{
		{"busy, then stored", []int{503, 429, 202}, 3, true},
		{"busy for too long", []int{503, 503, 503, 202}, 3, false},
		{"refused", []int{403, 202}, 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls, sizes := 0, map[int64]bool{}
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n, _ := io.Copy(io.Discard, r.Body)
				sizes[n] = true
				w.WriteHeader(c.codes[calls])
				calls++
				_, _ = io.WriteString(w, `{"run_id":1}`)
			}))
			defer ts.Close()
			f := filepath.Join(t.TempDir(), "r.xml")
			if err := os.WriteFile(f, []byte("<testsuite/>"), 0o644); err != nil {
				t.Fatal(err)
			}
			client := NewClient(ts.URL, "", "")
			client.UploadRetries = []time.Duration{time.Millisecond, time.Millisecond}
			_, err := client.Upload(context.Background(), UploadMeta{Suite: "s"}, []string{f})
			if calls != c.calls || (err == nil) != c.ok || len(sizes) != 1 {
				t.Errorf("%d calls, err %v, body sizes %v", calls, err, sizes)
			}
		})
	}
}
