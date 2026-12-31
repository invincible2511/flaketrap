package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/github"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

// fakeGitHub serves the runs and artifacts of acme/api.
type fakeGitHub struct {
	t *testing.T
	*httptest.Server
	artifacts []map[string]any
	// runs holds the attempts of each run, the first one first.
	runs  map[int64][]map[string]any
	pulls []map[string]any
	zips  map[int64][]byte

	defaultBranch string

	mu        sync.Mutex
	downloads map[int64]int
	bytes     int
	badAuth   []string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{t: t, defaultBranch: "main", runs: map[int64][]map[string]any{}, zips: map[int64][]byte{}, downloads: map[int64]int{}}
	// Artifacts are on another host, as they are at GitHub.
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/"), 10, 64)
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.Header.Get("Authorization") != "" {
			g.badAuth = append(g.badAuth, "the storage got the token")
		}
		g.downloads[id]++
		cw := &countingWriter{ResponseWriter: w}
		http.ServeContent(cw, r, "", time.Time{}, bytes.NewReader(g.zips[id]))
		g.bytes += cw.n
	}))
	t.Cleanup(storage.Close)
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("GET /repos/acme/api/actions/artifacts", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min((page-1)*100, len(g.artifacts))
		reply(w, map[string]any{"total_count": len(g.artifacts), "artifacts": g.artifacts[from:min(from+100, len(g.artifacts))]})
	})
	mux.HandleFunc("GET /repos/acme/api/actions/artifacts/{id}/zip", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/"+r.PathValue("id")+"?sig=secret", http.StatusFound)
	})
	run := func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		attempts := g.runs[id]
		n, err := strconv.Atoi(r.PathValue("n"))
		if err != nil {
			n = len(attempts)
		}
		if n < 1 || n > len(attempts) {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		reply(w, attempts[n-1])
	}
	mux.HandleFunc("GET /repos/acme/api/actions/runs/{id}", run)
	mux.HandleFunc("GET /repos/acme/api/actions/runs/{id}/attempts/{n}", run)
	mux.HandleFunc("GET /repos/acme/api", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"default_branch": g.defaultBranch})
	})
	mux.HandleFunc("GET /repos/acme/api/pulls", func(w http.ResponseWriter, _ *http.Request) { reply(w, g.pulls) })
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gh-token" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(g.Close)
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, e := range g.badAuth {
			t.Error(e)
		}
	})
	return g
}

// downloaded returns how often each artifact was loaded since the last call.
func (g *fakeGitHub) downloaded() map[int64]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.downloads
	g.downloads = map[int64]int{}
	return d
}

type countingWriter struct {
	http.ResponseWriter
	n int
}

func (w *countingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.n += n
	return n, err
}

// attempt describes one attempt of a run.
type attempt struct {
	at                         time.Time
	event, branch, sha, status string
	headRepo, workflow         string
	pr                         int
}

func (g *fakeGitHub) addRun(id int64, a attempt) {
	n := len(g.runs[id]) + 1
	created := a.at
	if n > 1 {
		created, _ = time.Parse(time.RFC3339, g.runs[id][0]["created_at"].(string))
	}
	pulls := []map[string]any{}
	if a.pr != 0 {
		pulls = append(pulls, map[string]any{"number": a.pr})
	}
	or := func(s, def string) string {
		if s == "" {
			return def
		}
		return s
	}
	g.runs[id] = append(g.runs[id], map[string]any{
		"id": id, "path": ".github/workflows/" + or(a.workflow, "ci") + ".yml", "event": or(a.event, "push"),
		"status": or(a.status, "completed"), "conclusion": "failure", "run_attempt": n, "run_number": 100 + id,
		"head_sha": a.sha, "head_branch": or(a.branch, "main"),
		"created_at": created.Format(time.RFC3339), "run_started_at": a.at.Format(time.RFC3339),
		"head_repository": map[string]any{"full_name": or(a.headRepo, "acme/api")},
		"head_commit":     map[string]any{"tree_id": strings.Repeat("a", 40-len(a.sha)) + a.sha, "timestamp": created.Add(-time.Hour).Format(time.RFC3339)},
		"pull_requests":   pulls,
	})
}

// addArtifact stores files, name to content, in the newest attempt of a run.
func (g *fakeGitHub) addArtifact(run int64, name string, files map[string]string) int64 {
	g.t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.Create(n)
		if err != nil {
			g.t.Fatal(err)
		}
		_, _ = io.WriteString(w, files[n])
	}
	if err := zw.Close(); err != nil {
		g.t.Fatal(err)
	}
	id := int64(1000 + len(g.artifacts))
	last := g.runs[run][len(g.runs[run])-1]
	at, _ := time.Parse(time.RFC3339, last["run_started_at"].(string))
	g.zips[id] = buf.Bytes()
	g.artifacts = slices.Insert(g.artifacts, 0, map[string]any{
		"id": id, "name": name, "size_in_bytes": buf.Len(), "expired": false, "created_at": at.Add(5 * time.Minute).Format(time.RFC3339),
		"workflow_run": map[string]any{"id": run, "head_sha": last["head_sha"], "repository_id": 1,
			"head_repository_id": map[bool]int{true: 1, false: 2}[last["head_repository"].(map[string]any)["full_name"] == "acme/api"]},
	})
	return id
}

// suiteXML is a report in which TestLock passes or fails and TestOK passes.
func suiteXML(lockFails bool) string {
	failure := ""
	if lockFails {
		failure = `<failure message="timed out waiting for lock">lock_test.go:41</failure>`
	}
	return `<testsuites><testsuite name="store"><testcase classname="store" name="TestLock" time="0.1">` + failure +
		`</testcase><testcase classname="store" name="TestOK" time="0.1"/></testsuite></testsuites>`
}

func lockReport(lockFails bool) map[string]string {
	return map[string]string{"reports/unit.xml": suiteXML(lockFails)}
}

func sha(n int) string { return fmt.Sprintf("%040x", 0xabc0000+n) }

func (g *fakeGitHub) run(t *testing.T, db string, args ...string) result {
	t.Helper()
	return runCLI(t, map[string]string{"GITHUB_API_URL": g.URL, "GITHUB_TOKEN": "gh-token"},
		append([]string{"import", "github", "-repo", "acme/api", "-db", db}, args...)...)
}

func storedRuns(t *testing.T, db string) []store.RunInfo {
	t.Helper()
	st, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.Runs(t.Context(), store.RunFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// importNow is what runCLI tells the command.
var importNow = start.Add(10 * 24 * time.Hour)

func TestImportGitHubFindsFlakyTest(t *testing.T) {
	g := newFakeGitHub(t)
	// Two commits failed first and passed when somebody ran them again.
	for i := range 6 {
		id := int64(1 + i)
		at := importNow.Add(-time.Duration(6-i) * 24 * time.Hour)
		g.addRun(id, attempt{at: at, sha: sha(i)})
		g.addArtifact(id, "coverage", map[string]string{"coverage.xml": `<coverage line-rate="1"/>`})
		g.addArtifact(id, "test-results", lockReport(i < 2))
		if i < 2 {
			g.addRun(id, attempt{at: at.Add(time.Hour), sha: sha(i)})
			g.addArtifact(id, "test-results", lockReport(false))
		}
	}
	db := filepath.Join(t.TempDir(), "f.db")

	r := g.run(t, db, "-dry-run")
	if r.code != 0 || !strings.Contains(r.stderr, "Found 6 workflow runs with reports, 8 artifacts") || strings.Contains(r.stderr, "variant") {
		t.Fatalf("dry run: %+v", r)
	}
	if n := len(g.downloaded()); n != 1+looks {
		t.Errorf("looked into %d artifacts, want one with reports and %d of the kind without", n, looks)
	}

	r = g.run(t, db)
	if r.code != 0 || !strings.Contains(r.stdout, "Imported 16 test results from 8 artifacts.") ||
		!strings.Contains(r.stdout, "FLAKY") || !strings.Contains(r.stdout, "store::TestLock") || strings.Contains(r.stdout, "TestOK") {
		t.Fatalf("import: %+v", r)
	}
	runs := storedRuns(t, db)
	if len(runs) != 8 {
		t.Fatalf("%d runs stored, want 8", len(runs))
	}
	first := runs[len(runs)-1]
	if first.Suite != "ci" || first.Repo != "acme/api" || first.SHA != sha(0) || first.Branch != "main" || first.CIRunID != "1" ||
		first.CIAttempt != 1 || first.Variant != "" || !first.StartedAt.Equal(importNow.Add(-6*24*time.Hour)) || first.CommitTime.IsZero() {
		t.Errorf("first run stored as %+v", first)
	}

	g.downloaded()
	r = g.run(t, db)
	if r.code != 0 || !strings.Contains(r.stderr, "Nothing new to import") || !strings.Contains(r.stdout, "TestLock") {
		t.Errorf("second import: %+v", r)
	}
	if d := g.downloaded(); len(d) > 1+looks || len(storedRuns(t, db)) != 8 {
		t.Errorf("the second import loaded %v again", d)
	}
}

// Only a protected branch can have a BROKEN test.
func TestImportGitHubDefaultBranch(t *testing.T) {
	g := newFakeGitHub(t)
	g.defaultBranch = "trunk"
	for i := range 6 {
		id := int64(1 + i)
		g.addRun(id, attempt{at: importNow.Add(-time.Duration(6-i) * time.Hour), sha: sha(i), branch: "trunk"})
		g.addArtifact(id, "junit", lockReport(i > 1))
	}
	r := g.run(t, filepath.Join(t.TempDir(), "f.db"))
	if r.code != 0 || !strings.Contains(r.stdout, "BROKEN") || !strings.Contains(r.stderr, "-protected main,master,trunk") {
		t.Errorf("import: %+v", r)
	}
}

// A test that fails on one system only is not flaky.
func TestImportGitHubKeepsSystemsApart(t *testing.T) {
	db := filepath.Join(t.TempDir(), "f.db")
	g := newFakeGitHub(t)
	for i := range 6 {
		id := int64(1 + i)
		g.addRun(id, attempt{at: importNow.Add(-time.Duration(6-i) * time.Hour), sha: sha(i), branch: "topic"})
		// One artifact for each system.
		g.addArtifact(id, "junit-linux-"+sha(i)[:10], lockReport(false))
		g.addArtifact(id, "junit-windows-"+strconv.Itoa(100+int(id)), lockReport(true))
		// One artifact with the reports of all systems.
		g.addArtifact(id, "all", map[string]string{"linux/unit.xml": suiteXML(false), "windows/unit.xml": suiteXML(true)})
	}
	r := g.run(t, db)
	if r.code != 0 || strings.Contains(r.stdout, "FLAKY  ") {
		t.Fatalf("import: %+v", r)
	}
	variants := map[string]int{}
	for _, run := range storedRuns(t, db) {
		variants[run.Variant]++
	}
	if want := map[string]int{"junit-linux": 6, "junit-windows": 6, "all/linux": 6, "all/windows": 6}; !maps.Equal(variants, want) {
		t.Errorf("variants %v, want %v", variants, want)
	}

	db = filepath.Join(t.TempDir(), "g.db")
	if r := g.run(t, db, "-artifact", "junit-*", "-suite", "unit", "-limit", "2"); r.code != 0 || !strings.Contains(r.stderr, "Older runs are left out") {
		t.Fatalf("import with a pattern: %+v", r)
	}
	variants = map[string]int{}
	for _, run := range storedRuns(t, db) {
		variants[run.Suite+" "+run.Variant]++
	}
	if want := map[string]int{"unit linux": 2, "unit windows": 2}; !maps.Equal(variants, want) {
		t.Errorf("variants with a pattern %v, want %v", variants, want)
	}
}

func TestImportGitHubPullRequests(t *testing.T) {
	g := newFakeGitHub(t)
	at := importNow.Add(-48 * time.Hour)
	add := func(id int64, a attempt, fails bool) {
		a.at = at.Add(time.Duration(id) * time.Hour)
		g.addRun(id, a)
		g.addArtifact(id, "junit", lockReport(fails))
	}
	// The same commit of a pull request, tested with two states of main.
	add(1, attempt{event: "pull_request", branch: "topic", sha: sha(1), pr: 7}, true)
	add(2, attempt{event: "pull_request", branch: "topic", sha: sha(1), pr: 7}, false)
	// Forks, whose number GitHub does not tell.
	add(3, attempt{event: "pull_request", branch: "main", sha: sha(2), headRepo: "eve/api"}, true)
	add(4, attempt{event: "pull_request", branch: "main", sha: sha(3), headRepo: "bob/api"}, true)
	// The code of these is not known, or they are not done.
	add(5, attempt{event: "workflow_run", sha: sha(4)}, true)
	add(6, attempt{status: "in_progress", sha: sha(5)}, true)
	pull := func(n int, repo, ref string, closed any) map[string]any {
		return map[string]any{"number": n, "created_at": at.Add(-time.Hour), "updated_at": importNow, "closed_at": closed,
			"head": map[string]any{"ref": ref, "repo": map[string]any{"full_name": repo}}}
	}
	g.pulls = []map[string]any{pull(8, "bob/api", "main", nil), pull(6, "bob/api", "main", at)}

	// Without the flag, a stranger cannot bring in evidence.
	db := filepath.Join(t.TempDir(), "f.db")
	if r := g.run(t, db); r.code != 0 || !strings.Contains(r.stderr, "Left out 2 workflow runs of forks") {
		t.Fatalf("import without forks: %+v", r)
	}
	if n := len(storedRuns(t, db)); n != 2 {
		t.Errorf("%d runs stored without those of forks, want 2", n)
	}
	if r := g.run(t, db, "-forks"); r.code != 0 || strings.Contains(r.stdout, "store::TestLock") {
		t.Fatalf("import: %+v", r)
	}
	got := map[string]string{}
	for _, r := range storedRuns(t, db) {
		got[r.CIRunID] = fmt.Sprintf("%s %d %s", r.Branch, r.PR, r.SHA)
	}
	want := map[string]string{
		"1": "topic 7 " + sha(1) + "-run1",
		"2": "topic 7 " + sha(1) + "-run2",
		"3": "eve:main 0 " + sha(2) + "-run3",
		"4": "main 8 " + sha(3) + "-run4",
	}
	if !maps.Equal(got, want) {
		t.Errorf("stored %v\nwant   %v", got, want)
	}
}

func TestImportGitHubToServer(t *testing.T) {
	g := newFakeGitHub(t)
	for id := range int64(3) {
		g.addRun(id+1, attempt{at: importNow.Add(-time.Duration(3-id) * time.Hour), sha: sha(int(id))})
		g.addArtifact(id+1, "junit", lockReport(false))
	}
	e := newWrapperEnv(t)
	report := filepath.Join(t.TempDir(), "unit.xml")
	if err := os.WriteFile(report, []byte(suiteXML(false)), 0o600); err != nil {
		t.Fatal(err)
	}
	// The CI sent run 2 itself.
	if r := runCLI(t, map[string]string{"FLAKETRAP_TOKEN": e.ingest}, "ingest", "-server", e.url, "-suite", "api", "-repo", "acme/api",
		"-run-id", "2", "-job", "test", "-sha", sha(1), report); r.code != 0 {
		t.Fatalf("direct upload: %+v", r)
	}
	run := func(server string) result {
		return runCLI(t, map[string]string{"GITHUB_API_URL": g.URL, "GITHUB_TOKEN": "gh-token", "FLAKETRAP_TOKEN": e.ingest},
			"import", "github", "-repo", "acme/api", "-server", server)
	}
	if r := run(e.url); r.code != 0 || !strings.Contains(r.stdout, "Imported 4 test results from 2 artifacts.") || !strings.Contains(r.stdout, e.url) {
		t.Fatalf("import: %+v", r)
	}
	if r := run(e.url); r.code != 0 || !strings.Contains(r.stderr, "Nothing new to import") {
		t.Errorf("second import: %+v", r)
	}
	runs, err := e.st.CIRuns(t.Context(), "acme/api")
	if err != nil {
		t.Fatal(err)
	}
	want := []store.CIRun{{RunID: "1", Attempt: 1, Job: "artifact junit"}, {RunID: "2", Job: "test"}, {RunID: "3", Attempt: 1, Job: "artifact junit"}}
	if !slices.Equal(runs, want) {
		t.Errorf("the server has %+v, want %+v", runs, want)
	}

	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	if r := run(old.URL); r.code != exitError || !strings.Contains(r.stderr, "too old") {
		t.Errorf("old server: %+v", r)
	}
	other := runCLI(t, map[string]string{"GITHUB_API_URL": g.URL, "GITHUB_TOKEN": "gh-token", "FLAKETRAP_TOKEN": e.ingest},
		"import", "github", "-repo", "acme/other", "-server", e.url)
	if other.code != exitError || !strings.Contains(other.stderr, "403") {
		t.Errorf("a token for another repository: %+v", other)
	}
}

func TestImportGitHubErrors(t *testing.T) {
	g := newFakeGitHub(t)
	db := filepath.Join(t.TempDir(), "f.db")
	r := g.run(t, db)
	if r.code != 0 || !strings.Contains(r.stderr, "No workflow run stored an artifact") {
		t.Errorf("no artifacts: %+v", r)
	}
	g.addRun(1, attempt{at: importNow.Add(-time.Hour), sha: sha(1)})
	g.addArtifact(1, "site", map[string]string{"index.html": "<html/>"})
	if r = g.run(t, db); r.code != 0 || !strings.Contains(r.stderr, "No artifact holds JUnit reports. There are: site") {
		t.Errorf("no reports: %+v", r)
	}
	if r = g.run(t, db, "-artifact", "junit*"); r.code != 0 || !strings.Contains(r.stderr, `No artifact matches "junit*". There are: site`) {
		t.Errorf("no match: %+v", r)
	}
	g.addArtifact(1, "junit", lockReport(true))
	g.addRun(2, attempt{at: importNow.Add(-2 * time.Hour), sha: sha(1), workflow: "nightly"})
	broken := g.addArtifact(2, "junit", lockReport(true))
	if r = g.run(t, db, "-suite", "api"); r.code != exitUsage || !strings.Contains(r.stderr, "ci, nightly") {
		t.Errorf("one suite for two workflows: %+v", r)
	}
	g.zips[broken] = bytes.Repeat([]byte("x"), len(g.zips[broken]))
	if r = g.run(t, db); r.code != 0 || !strings.Contains(r.stdout, "from 1 artifact. 1 could not be read.") {
		t.Errorf("broken artifact: %+v", r)
	}

	r = runCLI(t, map[string]string{"GITHUB_API_URL": g.URL, "GITHUB_TOKEN": "wrong"}, "import", "github", "-repo", "acme/api", "-db", db)
	if r.code != exitError || !strings.Contains(r.stderr, "does not accept the token") || strings.Contains(r.stderr, "wrong") {
		t.Errorf("wrong token: %+v", r)
	}
	r = runCLI(t, nil, "import", "github", "-repo", "acme/api", "-db", db)
	if r.code != exitError || !strings.Contains(r.stderr, "gh auth login") {
		t.Errorf("no token: %+v", r)
	}
	for _, args := range [][]string{{"import"}, {"import", "gitlab"}, {"import", "github", "-repo", "a/../b"}, {"import", "github", "-days", "0"}, {"import", "github", "x"}} {
		if r := runCLI(t, map[string]string{"GITHUB_TOKEN": "x"}, args...); r.code != exitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

// An import that stops halfway, a part that the server refuses, and a report
// that nobody can read must not lose other results silently.
func TestImportGitHubLosesNothing(t *testing.T) {
	g := newFakeGitHub(t)
	for id := range int64(3) {
		g.addRun(id+1, attempt{at: importNow.Add(-time.Duration(3-id) * time.Hour), sha: sha(int(id))})
		g.addArtifact(id+1, "junit", map[string]string{"linux/unit.xml": suiteXML(false), "windows/unit.xml": suiteXML(true), "windows/cut.xml": "<testsuite><testcase"})
	}
	e := newWrapperEnv(t)
	target, err := url.Parse(e.url)
	if err != nil {
		t.Fatal(err)
	}
	var (
		uploads atomic.Int64
		answer  func(upload int64) int
	)
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if code := answer(uploads.Add(1)); code != 0 {
				http.Error(w, `{"error":"no"}`, code)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	run := func() result {
		return runCLI(t, map[string]string{"GITHUB_API_URL": g.URL, "GITHUB_TOKEN": "gh-token", "FLAKETRAP_TOKEN": e.ingest},
			"import", "github", "-repo", "acme/api", "-server", server.URL)
	}
	stored := func() (n int) {
		t.Helper()
		runs, err := e.st.CIRuns(t.Context(), "acme/api")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range runs {
			if strings.HasPrefix(r.Job, artifactJob) {
				n++
			}
		}
		return n
	}

	answer = func(n int64) int { return map[bool]int{true: http.StatusForbidden}[n == 2] }
	if r := run(); r.code != exitError || stored() != 1 || !strings.Contains(r.stderr, "skipping unreadable reports") {
		t.Fatalf("stopped after one part, %d stored: %+v", stored(), r)
	}
	uploads.Store(0)
	answer = func(n int64) int { return map[bool]int{true: http.StatusRequestEntityTooLarge}[n == 4] }
	if r := run(); r.code != 0 || stored() != 5 || !strings.Contains(r.stderr, "the server refuses") || !strings.Contains(r.stdout, "1 could not be read") {
		t.Fatalf("one part refused, %d stored: %+v", stored(), r)
	}
	answer = func(int64) int { return 0 }
	if r := run(); r.code != 0 || stored() != 6 {
		t.Errorf("at the end %d stored, want both parts of 3 artifacts: %+v", stored(), r)
	}
	if r := run(); r.code != 0 || !strings.Contains(r.stderr, "Nothing new to import") {
		t.Errorf("nothing is left: %+v", r)
	}
}

func TestBudgetGoesInOrder(t *testing.T) {
	b := newBudget(2, 4)
	var wg sync.WaitGroup
	got := make([]chan int, 4)
	for i := range got {
		got[i] = make(chan int, 1)
		// The last jobs ask first.
		wg.Go(func() {
			time.Sleep(time.Duration(4-i) * 5 * time.Millisecond)
			n, err := b.take(t.Context(), i, []uint64{1, 2 << 20, 9 << 20, 0}[i])
			if err != nil {
				t.Error(err)
			}
			got[i] <- n
		})
	}
	for i, want := range []int{1, 2, 2, 0} {
		n := <-got[i]
		if n != want {
			t.Errorf("job %d took %d MB, want %d", i, n, want)
		}
		b.release(n)
	}
	wg.Wait()
}

// Looking into a large artifact must not download all of it.
func TestImportGitHubReadsParts(t *testing.T) {
	g := newFakeGitHub(t)
	noise := make([]byte, 12<<20)
	src := rand.NewChaCha8([32]byte{})
	_, _ = src.Read(noise)
	g.addRun(1, attempt{at: importNow.Add(-time.Hour), sha: sha(1)})
	g.addArtifact(1, "build", map[string]string{"a.bin": string(noise), "b/unit.xml": suiteXML(true), "c.bin": string(noise)})
	r := g.run(t, filepath.Join(t.TempDir(), "f.db"))
	if r.code != 0 || !strings.Contains(r.stdout, "Imported 2 test results") {
		t.Fatalf("import: %+v", r)
	}
	// The server can still be at work on a part that the import gave up.
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bytes > 10<<20 {
		t.Errorf("downloaded %d MB of a 24 MB artifact twice for 1 KB", g.bytes>>20)
	}
}

func TestSplitRemote(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/acme/api.git\n":          "github.com acme/api",
		"https://x-token:secret@github.com/acme/api": "github.com acme/api",
		"git@github.com:acme/api.git":                "github.com acme/api",
		"ssh://git@ssh.github.com:443/acme/api.git":  "github.com acme/api",
		"https://git.acme.dev/acme/api/":             "git.acme.dev acme/api",
	} {
		host, repo := splitRemote(remote)
		if got := host + " " + repo; got != want {
			t.Errorf("%q: got %q, want %q", remote, got, want)
		}
	}
}

// The remote of a clone chooses the host, so another host must not get the
// token for github.com.
func TestGitHubTokenStaysAtItsHost(t *testing.T) {
	a := &app{getenv: func(k string) string {
		return map[string]string{"GH_TOKEN": "public", "GH_ENTERPRISE_TOKEN": "own", "GH_HOST": "git.acme.dev"}[k]
	}}
	for host, want := range map[string]string{"github.com": "public", "": "public", "git.acme.dev": "own", "GIT.acme.dev": "own", "gitlab.com": ""} {
		if got := a.githubToken(t.Context(), host); got != want {
			t.Errorf("%q gets the token %q, want %q", host, got, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	run := github.Run{ID: 52921354839, Number: 1234, HeadSHA: "be803ba29f91699ba6781cd2a36c7333425920a3"}
	for name, want := range map[string]string{
		"junit-xml-17":            "junit-xml-17",
		"junit--odd":              "junit--odd",
		"junit-52921354839-linux": "junit-linux",
		"reports_be803ba_py3.12":  "reports_py3.12",
		"results-1234":            "results",
		"results-12":              "results-12",
		"be803ba29f91699ba6781cd2a36c7333425920a3": "",
	} {
		if got := cleanName(name, run); got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

func TestSeparate(t *testing.T) {
	r := func(key string, o junit.Outcome) junit.Result {
		return junit.Result{Key: key, Classname: "c", Name: key, Outcome: o, Attempts: 1}
	}
	same := separate([]reportFile{{"1", "a", "u", []junit.Result{r("x", junit.Passed)}}, {"2", "b", "u", []junit.Result{r("y", junit.Passed)}}})
	if len(same) != 1 || same[0].variant != "" || len(same[0].files) != 2 {
		t.Errorf("modules were taken apart: %+v", same)
	}
	apart := separate([]reportFile{{"1", "a", "u", []junit.Result{r("x", junit.Passed)}}, {"2", "b", "u", []junit.Result{r("x", junit.Failed)}}})
	if len(apart) != 2 || apart[0].variant != "a" || apart[1].variant != "b" {
		t.Errorf("systems were mixed: %+v", apart)
	}
	inOne := separate([]reportFile{
		{"1", ".", "py39", []junit.Result{r("x", junit.Failed)}}, {"2", ".", "py313", []junit.Result{r("x", junit.Passed)}},
		{"3", ".", "lint", []junit.Result{r("z", junit.Passed)}}, {"4", ".", "docs", []junit.Result{r("w", junit.Passed)}},
	})
	if len(inOne) != 3 || inOne[0].variant != "py39" || inOne[1].variant != "py313" || inOne[2].variant != "" || len(inOne[2].files) != 2 {
		t.Errorf("jobs in one directory were mixed: %+v", inOne)
	}
}

func TestStableName(t *testing.T) {
	for name, want := range map[string]string{
		"py39": "py39", "windows-2022": "windows-2022", "shard-2": "shard-2", "retry": "", "junit_retry_1": "junit",
		"junit-attempt-2": "junit", "rerun1.unit": "unit", "entry": "entry", "country-1": "country-1",
		"results-9f8a7b6c5d": "results", "deadbeef": "deadbeef", "junit-20593748213": "junit",
		"py39-2026-12-31": "py39", "py39-20261231T101500Z": "py39",
		"a-4e1f22ab-0c9d-4e11-9a77-0123456789ab": "a", "linux/attempt-1": "linux", "attempt-1/linux": "linux",
	} {
		if got := stableName(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// A test that failed and then passed is what the import looks for, however the
// files of the attempts are called.
func TestImportGitHubFindsRetriesInFiles(t *testing.T) {
	for name, files := range map[string]func(run int) [2]string{
		"retry":  func(int) [2]string { return [2]string{"first.xml", "retry.xml"} },
		"number": func(int) [2]string { return [2]string{"junit-attempt-1.xml", "junit-attempt-2.xml"} },
		"dir":    func(int) [2]string { return [2]string{"attempt-1/r.xml", "attempt-2/r.xml"} },
		"hash": func(n int) [2]string {
			return [2]string{fmt.Sprintf("r-%x.xml", 0xabc12345+n), fmt.Sprintf("r-%x.xml", 0xdef12345+n)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeGitHub(t)
			for i := range 6 {
				id := int64(1 + i)
				g.addRun(id, attempt{at: importNow.Add(-time.Duration(6-i) * 24 * time.Hour), sha: sha(i)})
				f := files(i)
				reports := map[string]string{f[0]: suiteXML(i%2 == 0)}
				if i%2 == 0 {
					reports[f[1]] = suiteXML(false)
				}
				g.addArtifact(id, "junit", reports)
			}
			r := g.run(t, filepath.Join(t.TempDir(), "f.db"))
			if r.code != 0 || !strings.Contains(r.stdout, "store::TestLock") || !strings.Contains(r.stdout, "FLAKY") {
				t.Errorf("%+v", r)
			}
		})
	}
}

// Whoever opens a pull request must not decide what is imported.
func TestImportGitHubForksHideNothing(t *testing.T) {
	g := newFakeGitHub(t)
	for i := range 3 {
		id := int64(1 + i)
		g.addRun(id, attempt{at: importNow.Add(-time.Duration(9-i) * time.Hour), sha: sha(i)})
		g.addArtifact(id, "junit", lockReport(false))
	}
	for i := range 4 {
		id := int64(10 + i)
		g.addRun(id, attempt{at: importNow.Add(-time.Duration(4-i) * time.Hour), sha: sha(10 + i), event: "pull_request", headRepo: "eve/api"})
		g.addArtifact(id, []string{"junit", "junit", "junit", "junit-x"}[i], map[string]string{"r.xml": []string{"<x/>", "<x/>", "<x/>", suiteXML(true)}[i]})
	}
	db := filepath.Join(t.TempDir(), "f.db")
	r := g.run(t, db)
	if r.code != 0 || !strings.Contains(r.stderr, "Left out 4 workflow runs of forks") || strings.Contains(r.stderr, "variant") || len(storedRuns(t, db)) != 3 {
		t.Errorf("%d stored: %+v", len(storedRuns(t, db)), r)
	}

	only := newFakeGitHub(t)
	only.addRun(1, attempt{at: importNow.Add(-time.Hour), sha: sha(1), event: "pull_request", headRepo: "eve/api"})
	only.addArtifact(1, "junit", lockReport(true))
	if r := only.run(t, filepath.Join(t.TempDir(), "f.db")); r.code != 0 || !strings.Contains(r.stderr, "Left out 1 workflow run of forks") {
		t.Errorf("only forks: %+v", r)
	}
}

// The directory of the artifact tells the size, so nobody waits for the
// download of a report that is too large.
func TestExtractRefusesLargeReportsEarly(t *testing.T) {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, err := zw.Create("r.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, `<testsuite><testcase name="a"><system-out>`+strings.Repeat("log\n", 1<<18)+`</system-out></testcase></testsuite>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	n, ok, err := extract(zr.File[0], filepath.Join(t.TempDir(), "r.xml"), 512<<10)
	if ok || err == nil || !strings.Contains(err.Error(), "larger than") || n > 64<<10 {
		t.Errorf("read %d bytes, ok %v, error %v", n, ok, err)
	}
	if n, ok, err = extract(zr.File[0], filepath.Join(t.TempDir(), "r.xml"), 2<<20); !ok || err != nil || n < 1<<20 {
		t.Errorf("a report within the limit: read %d bytes, ok %v, error %v", n, ok, err)
	}
}
