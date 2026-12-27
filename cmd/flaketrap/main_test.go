package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/store"
)

const e2eDir = "../../testdata/e2e"

var start = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	a := &app{
		stdout: &out,
		stderr: &errb,
		getenv: func(k string) string { return env[k] },
		now:    func() time.Time { return start.Add(10 * 24 * time.Hour) },
		log:    slog.New(slog.NewTextHandler(&errb, nil)),
	}
	code := a.run(context.Background(), args)
	return result{code, out.String(), errb.String()}
}

type reportJSON struct {
	Tests []struct {
		Key          string  `json:"key"`
		State        string  `json:"state"`
		Score        float64 `json:"score"`
		Runs         int     `json:"runs"`
		MixedCommits int     `json:"mixed_commits"`
		RedRuns      int     `json:"red_runs"`
		LastFailure  string  `json:"last_failure"`
	} `json:"tests"`
}

func decode(t *testing.T, s string) map[string]string {
	t.Helper()
	var r reportJSON
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	states := map[string]string{}
	for _, tt := range r.Tests {
		states[tt.Key] = tt.State
	}
	return states
}

// sequence is six main-branch runs on distinct commits. TestFlaky fails
// once and passes on rerun in two of them; TestBroken always fails.
var sequence = []string{"clean.xml", "flaky.xml", "clean.xml", "flaky.xml", "clean.xml", "clean.xml"}

func TestEndToEndIngestAndReport(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ft.db")
	for i, file := range sequence {
		r := runCLI(t, nil, "ingest", "-db", db, "-suite", "e2e", "-repo", "acme/api",
			"-sha", fmt.Sprintf("c%d", i), "-branch", "main",
			"-time", start.Add(time.Duration(i)*time.Hour).Format(time.RFC3339),
			filepath.Join(e2eDir, file))
		if r.code != exitOK || !strings.Contains(r.stdout, "ingested run") {
			t.Fatalf("ingest %d: code %d\nstdout: %s\nstderr: %s", i, r.code, r.stdout, r.stderr)
		}
	}
	dup := runCLI(t, nil, "ingest", "-db", db, "-suite", "e2e", "-repo", "acme/api",
		"-sha", "c1", "-branch", "main", filepath.Join(e2eDir, "flaky.xml"))
	if dup.code != exitOK || !strings.Contains(dup.stdout, "already ingested") {
		t.Fatalf("re-ingest: %+v", dup)
	}

	now := start.Add(24 * time.Hour).Format(time.RFC3339)
	r := runCLI(t, nil, "report", "-db", db, "-format", "json", "-now", now)
	if r.code != exitOK {
		t.Fatalf("report: %+v", r)
	}
	got := decode(t, r.stdout)
	want := map[string]string{
		"example.com/e2e::TestFlaky":  "FLAKY",
		"example.com/e2e::TestBroken": "BROKEN",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("report states = %v, want %v\n%s", got, want, r.stdout)
	}
	var full reportJSON
	_ = json.Unmarshal([]byte(r.stdout), &full)
	for _, tt := range full.Tests {
		if tt.Key == "example.com/e2e::TestFlaky" && (tt.MixedCommits != 2 || tt.Runs != 6 || tt.Score <= 0) {
			t.Errorf("flaky evidence = %+v", tt)
		}
		if tt.Key == "example.com/e2e::TestBroken" && (tt.RedRuns != 6 || !strings.Contains(tt.LastFailure, "expected status 200")) {
			t.Errorf("broken evidence = %+v", tt)
		}
	}

	all := runCLI(t, nil, "report", "-db", db, "-format", "json", "-state", "all", "-now", now)
	if s := decode(t, all.stdout)["example.com/e2e::TestStable"]; s != "HEALTHY" {
		t.Errorf("TestStable = %q, want HEALTHY", s)
	}

	text := runCLI(t, nil, "report", "-db", db, "-suite", "e2e", "-now", now)
	for _, w := range []string{"STATE", "FLAKY", "BROKEN", "example.com/e2e::TestFlaky"} {
		if !strings.Contains(text.stdout, w) {
			t.Errorf("text report lacks %q:\n%s", w, text.stdout)
		}
	}
}

func TestEndToEndGitHubEnv(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ft.db")
	env := map[string]string{
		"GITHUB_ACTIONS": "true", "GITHUB_SHA": "abc", "GITHUB_REF": "refs/heads/main",
		"GITHUB_REF_NAME": "main", "GITHUB_RUN_ID": "1", "GITHUB_JOB": "test", "GITHUB_RUN_ATTEMPT": "1",
	}
	ingest := func(file string) result {
		return runCLI(t, env, "ingest", "-db", db, "-suite", "e2e", filepath.Join(e2eDir, file))
	}
	first := ingest("clean.xml")
	// The same reports from the same run, job and attempt: a retried
	// upload step, not a new run.
	retry := ingest("clean.xml")
	// GITHUB_JOB is the YAML job id, shared by every matrix leg and shard,
	// so other reports in the same job are a separate upload.
	shard := ingest("flaky.xml")
	if first.code != exitOK || !strings.Contains(retry.stdout, "already ingested") || !strings.Contains(shard.stdout, "ingested run 2") {
		t.Fatalf("first %+v\nretry %+v\nshard %+v", first, retry, shard)
	}
	env["GITHUB_RUN_ATTEMPT"] = "2"
	if rerun := ingest("clean.xml"); !strings.Contains(rerun.stdout, "ingested run 3") {
		t.Fatalf("rerun %+v", rerun)
	}
}

func TestIngestSkipsUnreadableFiles(t *testing.T) {
	dir := t.TempDir()
	copyFile(t, filepath.Join(e2eDir, "flaky.xml"), filepath.Join(dir, "a.xml"))
	if err := os.WriteFile(filepath.Join(dir, "b.xml"), []byte("<testsuite><testcase"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, nil, "ingest", "-db", filepath.Join(t.TempDir(), "ft.db"), "-suite", "s", dir)
	if r.code != exitOK || !strings.Contains(r.stdout, "1 files, 3 tests") || !strings.Contains(r.stdout, "1 unreadable files skipped") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.stderr, "b.xml") {
		t.Errorf("the bad file is not reported: %s", r.stderr)
	}
}

// writeRuns lays out the e2e sequence as analyze run directories.
func writeRuns(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	for i, file := range sequence {
		run := filepath.Join(dir, fmt.Sprintf("run%d", i))
		if err := os.MkdirAll(run, 0o755); err != nil {
			t.Fatal(err)
		}
		copyFile(t, filepath.Join(e2eDir, file), filepath.Join(run, "report.xml"))
		meta := fmt.Sprintf(`{"sha": "c%d", "branch": %q, "time": %q}`, i, branch,
			start.Add(time.Duration(i)*time.Hour).Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(run, runMetaFile), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAnalyzeHonoursProtectedBranches(t *testing.T) {
	dir := writeRuns(t, "feature/x")
	// Failures on an unprotected branch are not BROKEN evidence.
	r := runCLI(t, nil, "analyze", "-format", "json", dir)
	if got := decode(t, r.stdout); got["example.com/e2e::TestBroken"] != "" || got["example.com/e2e::TestFlaky"] != "FLAKY" {
		t.Fatalf("default protection: %v", got)
	}
	r = runCLI(t, nil, "analyze", "-format", "json", "-protected", "main,feature/*", dir)
	if got := decode(t, r.stdout); got["example.com/e2e::TestBroken"] != "BROKEN" {
		t.Fatalf("with -protected: %v", got)
	}
}

func TestEndToEndAnalyze(t *testing.T) {
	dir := writeRuns(t, "main")
	r := runCLI(t, nil, "analyze", "-format", "json", dir)
	if r.code != exitOK {
		t.Fatalf("analyze: %+v", r)
	}
	got := decode(t, r.stdout)
	if got["example.com/e2e::TestFlaky"] != "FLAKY" || got["example.com/e2e::TestBroken"] != "BROKEN" || len(got) != 2 {
		t.Fatalf("analyze states = %v\n%s", got, r.stdout)
	}

	// Loose files work too; each file is a run of its own.
	loose := runCLI(t, nil, "analyze", "-state", "all", filepath.Join(e2eDir, "flaky.xml"))
	if loose.code != exitOK || !strings.Contains(loose.stdout, "NEW") {
		t.Fatalf("analyze file: %+v", loose)
	}
}

func TestCLIErrors(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.xml")
	if err := os.WriteFile(bad, []byte("<testsuite><testcase"), 0o644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "ft.db")
	tests := []struct {
		name string
		args []string
		code int
		msg  string
	}{
		{"no command", nil, exitUsage, "Usage"},
		{"unknown command", []string{"frobnicate"}, exitUsage, "unknown command"},
		{"help", []string{"help"}, exitOK, ""},
		{"command help", []string{"ingest", "-h"}, exitOK, "Usage: flaketrap ingest"},
		{"version", []string{"version"}, exitOK, ""},
		{"ingest without suite", []string{"ingest", "-db", db, bad}, exitUsage, "-suite is required"},
		{"ingest without files", []string{"ingest", "-db", db, "-suite", "s"}, exitUsage, "no report files"},
		{"ingest bad flag", []string{"ingest", "-nope"}, exitUsage, "nope"},
		{"ingest bad time", []string{"ingest", "-db", db, "-suite", "s", "-time", "yesterday", bad}, exitUsage, "RFC 3339"},
		{"ingest malformed xml", []string{"ingest", "-db", db, "-suite", "s", bad}, exitError, "malformed XML"},
		{"ingest missing file", []string{"ingest", "-db", db, "-suite", "s", "missing.xml"}, exitError, "missing.xml"},
		{"ingest glob without match", []string{"ingest", "-db", db, "-suite", "s", "nothing/**/*.xml"}, exitError, "no files match"},
		{"ingest bad strip", []string{"ingest", "-db", db, "-suite", "s", "-strip", "(", bad}, exitUsage, "-strip"},
		{"report bad state", []string{"report", "-db", db, "-state", "odd"}, exitUsage, "unknown state"},
		{"report bad format", []string{"report", "-db", db, "-format", "xml"}, exitUsage, "-format"},
		{"analyze nothing", []string{"analyze"}, exitUsage, "no directories"},
		{"analyze malformed", []string{"analyze", bad}, exitError, "malformed XML"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runCLI(t, nil, tt.args...)
			if r.code != tt.code {
				t.Fatalf("code = %d, want %d\nstdout: %s\nstderr: %s", r.code, tt.code, r.stdout, r.stderr)
			}
			if !strings.Contains(r.stdout+r.stderr, tt.msg) {
				t.Errorf("output lacks %q\nstdout: %s\nstderr: %s", tt.msg, r.stdout, r.stderr)
			}
		})
	}
}

func TestExpandGlobs(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"a/r1.xml", "a/b/r2.xml", "a/b/notes.txt", "c/r3.xml"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		pattern string
		want    int
	}{
		{filepath.Join(dir, "a", "**", "*.xml"), 2},
		{filepath.Join(dir, "**", "*.xml"), 3},
		{filepath.Join(dir, "*", "*.xml"), 2},
		{filepath.Join(dir, "a"), 2},
		{filepath.Join(dir, "c", "r3.xml"), 1},
	}
	for _, tt := range tests {
		got, err := expand([]string{tt.pattern, tt.pattern})
		if err != nil {
			t.Fatalf("expand(%q): %v", tt.pattern, err)
		}
		if len(got) != tt.want {
			t.Errorf("expand(%q) = %v, want %d files", tt.pattern, got, tt.want)
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
}

func TestEndToEndGitLabEnv(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ft.db")
	env := map[string]string{
		"GITLAB_CI": "true", "CI_PROJECT_PATH": "group/app", "CI_COMMIT_SHA": "abc",
		"CI_COMMIT_REF_NAME": "feature/x", "CI_MERGE_REQUEST_SOURCE_BRANCH_NAME": "feature/x",
		"CI_MERGE_REQUEST_IID": "12", "CI_PIPELINE_ID": "900", "CI_JOB_NAME": "unit",
		"CI_COMMIT_TIMESTAMP": "2026-12-20T09:30:00+01:00",
	}
	if r := runCLI(t, env, "ingest", "-db", db, "-suite", "e2e", filepath.Join(e2eDir, "clean.xml")); r.code != exitOK {
		t.Fatalf("ingest: %+v", r)
	}
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.Runs(context.Background(), store.RunFilter{})
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	r := runs[0]
	if r.Repo != "group/app" || r.Branch != "feature/x" || r.PR != 12 || r.CIRunID != "900" || r.CIJob != "unit" {
		t.Fatalf("run = %+v", r)
	}
	if want := time.Date(2026, 12, 20, 8, 30, 0, 0, time.UTC); !r.CommitTime.Equal(want) {
		t.Fatalf("commit time = %v, want %v", r.CommitTime, want)
	}
}

func TestReportDoesNotEchoStrayToken(t *testing.T) {
	r := runCLI(t, nil, "report", "x", "-token", "s3cret")
	if r.code != 2 || !strings.Contains(r.stderr, "takes no arguments, got 3") || strings.Contains(r.stderr, "s3cret") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestReportGitHubCheck(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "ft.db")
	repo := filepath.Join(dir, "repo")
	src := filepath.Join(repo, "svc", "pkg", "a_test.go")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	xml := filepath.Join(dir, "r.xml")
	if err := os.WriteFile(xml, []byte(`<testsuite><testcase classname="acme/svc/pkg" name="TestA"><failure>a_test.go:9: boom</failure></testcase></testsuite>`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	if r := runCLI(t, nil, "ingest", "-db", db, "-suite", "api", "-sha", "abc", xml); r.code != exitOK {
		t.Fatalf("ingest: %+v", r)
	}
	t.Chdir(filepath.Join(repo, "svc"))
	r := runCLI(t, nil, "report", "-db", db, "-run", "1", "-format", "github-check", "-head-sha", "def", "-exit-code", "1")
	if r.code != exitOK || strings.Count(r.stdout, "\n") != 1 {
		t.Fatalf("report: %+v", r)
	}
	for _, want := range []string{`"head_sha":"def"`, `"conclusion":"failure"`, `"path":"svc/pkg/a_test.go","start_line":9`} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("missing %s in %s", want, r.stdout)
		}
	}
	for _, args := range [][]string{{"-format", "github-check"}, {"-run", "1", "-format", "github-check", "-exit-code", "x"}} {
		if r := runCLI(t, nil, append([]string{"report", "-db", db}, args...)...); r.code != exitUsage {
			t.Errorf("report %v: code %d", args, r.code)
		}
	}
}

func TestReportWaitsForAPendingRun(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprintf(w, `{"run":{"id":1,"suite":"api"},"tests":[],"pending":%t}`, calls < 2)
	}))
	defer ts.Close()
	r := runCLI(t, nil, "report", "-server", ts.URL, "-run", "1", "-wait", "0")
	if r.code != exitOK || calls != 1 || !strings.Contains(r.stdout, "not scored this run yet") {
		t.Fatalf("-wait 0: %d calls, %+v", calls, r)
	}
	calls = 0
	r = runCLI(t, nil, "report", "-server", ts.URL, "-run", "1")
	if r.code != exitOK || calls != 2 || strings.Contains(r.stdout, "not scored this run yet") {
		t.Fatalf("default wait: %d calls, %+v", calls, r)
	}
}

func TestTokenSignout(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ft.db")
	if r := runCLI(t, nil, "token", "create", "-db", db, "-scope", "read"); r.code != exitOK {
		t.Fatalf("create: %+v", r)
	}
	if r := runCLI(t, nil, "token", "signout", "-db", db, "1"); r.code != exitOK || !strings.Contains(r.stdout, "signed out") {
		t.Fatalf("signout: %+v", r)
	}
	if r := runCLI(t, nil, "token", "signout", "-db", db, "9"); r.code != exitError {
		t.Fatalf("unknown token: %+v", r)
	}
}

func TestStrayTokenIsNotEchoed(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ft.db")
	for _, args := range [][]string{
		{"ingest", "-db", db, "-suite", "x", filepath.Join(e2eDir, "clean.xml"), "-token=ft_s3cret"},
		{"token", "revoke", "-db", db, "ft_s3cret"},
	} {
		if r := runCLI(t, nil, args...); r.code == exitOK || strings.Contains(r.stdout+r.stderr, "s3cret") {
			t.Errorf("%v: code %d, %s", args[:2], r.code, r.stderr)
		}
	}
}
