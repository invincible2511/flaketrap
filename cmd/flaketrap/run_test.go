package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/server"
	"github.com/invincible2511/flaketrap/internal/store"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

// TestMain lets the test binary stand in for a test command: with
// FT_HELPER_EXIT set it writes FT_HELPER_REPORT (if set) and exits.
func TestMain(m *testing.M) {
	if code := os.Getenv("FT_HELPER_EXIT"); code != "" {
		if os.Getenv("FT_HELPER_ENVCHECK") != "" && (os.Getenv("FLAKETRAP_TOKEN") != "" || os.Getenv("GH_TOKEN") != "" || os.Getenv("FLAKETRAP_DB") != "") {
			os.Exit(42)
		}
		if p := os.Getenv("FT_HELPER_REPORT2"); p != "" {
			_ = os.WriteFile(p, []byte(os.Getenv("FT_HELPER_XML2")), 0o644)
		}
		if p := os.Getenv("FT_HELPER_REPORT"); p != "" {
			if err := os.WriteFile(p, []byte(os.Getenv("FT_HELPER_XML")), 0o644); err != nil {
				os.Exit(99)
			}
		}
		n, _ := strconv.Atoi(code)
		os.Exit(n)
	}
	os.Exit(m.Run())
}

const (
	xmlFlakyFails = `<testsuite><testcase classname="pkg" name="TestOK"/><testcase classname="pkg" name="TestFlaky"><failure>lock timeout</failure></testcase></testsuite>`
	xmlNewError   = `<testsuite><testcase classname="pkg" name="TestFlaky"><failure>nil pointer</failure></testcase></testsuite>`
	xmlTwoFail    = `<testsuite><testcase classname="pkg" name="TestFlaky"><failure>x</failure></testcase><testcase classname="pkg" name="TestNew"><failure>y</failure></testcase></testsuite>`
	xmlBrokenFail = `<testsuite><testcase classname="pkg" name="TestBroken"><failure>always</failure></testcase></testsuite>`
	xmlAllPass    = `<testsuite><testcase classname="pkg" name="TestOK"/></testsuite>`
)

type wrapperEnv struct {
	t      *testing.T
	st     *store.Store
	url    string
	ingest string
	dir    string
}

// newWrapperEnv starts a server whose store already knows pkg::TestFlaky
// (quarantined, FLAKY) and pkg::TestBroken (quarantined, but BROKEN).
func newWrapperEnv(t *testing.T) *wrapperEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, testdb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := start.AddDate(0, 0, 10) // runCLI's clock
	for i := range 6 {
		run := store.Run{Repo: "acme/api", Suite: "api", SHA: fmt.Sprintf("c%d", i), Branch: "main",
			StartedAt: now.Add(time.Duration(i-10) * time.Hour), IdemKey: fmt.Sprintf("seed%d", i)}
		if _, err := st.Ingest(ctx, run, []junit.Result{
			{Key: "pkg::TestBroken", Classname: "pkg", Name: "TestBroken", Outcome: junit.Failed, Attempts: 1, FailedAttempts: 1},
			{Key: "pkg::TestFlaky", Classname: "pkg", Name: "TestFlaky", Outcome: junit.Passed, Attempts: 2, FailedAttempts: 1,
				Message: "lock timeout", FailureFP: junit.Fingerprint("lock timeout")},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Rescore(ctx, now, score.DefaultConfig(), store.ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pkg::TestFlaky", "pkg::TestBroken"} {
		if err := st.Quarantine(ctx, store.QuarantineRequest{TestRef: store.TestRef{Suite: "api", Key: k}, Actor: "test"}, now); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := server.New(server.Config{Store: st, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	tok, _, err := st.CreateToken(ctx, "ci", store.ScopeIngest, "acme/api", now)
	if err != nil {
		t.Fatal(err)
	}
	return &wrapperEnv{t: t, st: st, url: ts.URL, ingest: tok, dir: dir}
}

// wrap runs "flaketrap run" around the helper, which exits with code and
// writes xml unless xml is empty.
func (e *wrapperEnv) wrap(code int, xml string, extra ...string) result {
	e.t.Helper()
	report := filepath.Join(e.dir, "out", "report.xml")
	_ = os.MkdirAll(filepath.Dir(report), 0o755)
	_ = os.Remove(report)
	e.t.Setenv("FT_HELPER_EXIT", strconv.Itoa(code))
	e.t.Setenv("FT_HELPER_XML", xml)
	if xml != "" {
		e.t.Setenv("FT_HELPER_REPORT", report)
	} else {
		e.t.Setenv("FT_HELPER_REPORT", "")
	}
	args := append([]string{"run", "-suite", "api", "-repo", "acme/api", "-junit", filepath.Join(e.dir, "out", "*.xml"),
		"-quarantine", filepath.Join(e.dir, "missing.yaml")}, extra...)
	args = append(args, "--", os.Args[0])
	env := map[string]string{"FLAKETRAP_TOKEN": e.ingest}
	r := runCLI(e.t, env, args...)
	return r
}

func TestRunExitCodeMatrix(t *testing.T) {
	e := newWrapperEnv(t)
	server := []string{"-server", e.url}
	cases := []struct {
		name   string
		code   int
		xml    string
		extra  []string
		want   int
		stderr string
	}{
		{"success passes through", 0, xmlAllPass, server, 0, ""},
		{"quarantined failure is muted", 1, xmlFlakyFails, server, 0, "all 1 failing tests are quarantined (server)"},
		{"unquarantined failure keeps status", 3, xmlTwoFail, server, 3, "2 of 2 failing tests are not muted"},
		{"new error of a quarantined test keeps status", 1, xmlNewError, server, 1, "pkg::TestFlaky (quarantined, but this error is new)"},
		{"BROKEN is never muted", 1, xmlBrokenFail, server, 1, "pkg::TestBroken"},
		{"no report keeps status", 2, "", server, 2, "no usable JUnit report"},
		{"no failing case keeps status", 1, xmlAllPass, server, 1, "no test case did"},
		{"unparseable report keeps status", 1, "<testsuite><testcase", server, 1, "no usable JUnit report"},
		{"unreachable server and no file keeps status", 1, xmlFlakyFails, []string{"-server", "http://127.0.0.1:1"}, 1, "no quarantine list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := e.wrap(c.code, c.xml, c.extra...)
			if r.code != c.want || !strings.Contains(r.stderr, c.stderr) {
				t.Fatalf("code %d, want %d\nstderr: %s", r.code, c.want, r.stderr)
			}
		})
	}
}

func TestRunFallsBackToCommittedFile(t *testing.T) {
	e := newWrapperEnv(t)
	qfile := filepath.Join(e.dir, "quarantine.yaml")
	exp := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	if err := os.WriteFile(qfile, []byte("version: 1\nsuite: api\ntests:\n  - key: pkg::TestFlaky\n    mode: mute\n    expires: \""+exp+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := e.wrap(1, xmlFlakyFails, "-server", "http://127.0.0.1:1", "-quarantine", qfile)
	if r.code != 0 || !strings.Contains(r.stderr, "quarantine.yaml") {
		t.Fatalf("code %d\nstderr: %s", r.code, r.stderr)
	}
	if err := os.WriteFile(qfile, []byte("version: 1\nsuite: web\ntests:\n  - key: pkg::TestFlaky\n    mode: mute\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := e.wrap(1, xmlFlakyFails, "-quarantine", qfile); r.code != 1 || !strings.Contains(r.stderr, `for suite "web"`) {
		t.Fatalf("other suite's file used: code %d\nstderr: %s", r.code, r.stderr)
	}
	expired := start.AddDate(0, 0, 8).Format("2006-01-02") // runCLI's clock is start + 10 days
	if err := os.WriteFile(qfile, []byte("version: 1\nsuite: api\ntests:\n  - key: pkg::TestFlaky\n    mode: mute\n    expires: \""+expired+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := e.wrap(1, xmlFlakyFails, "-quarantine", qfile); r.code != 1 {
		t.Fatalf("expired entry muted: code %d\nstderr: %s", r.code, r.stderr)
	}
}

// The exported file must decide like the server it came from.
func TestExportedFileMutesOnlyKnownErrors(t *testing.T) {
	e := newWrapperEnv(t)
	qfile := filepath.Join(e.dir, "quarantine.yaml")
	if r := runCLI(t, map[string]string{"FLAKETRAP_TOKEN": e.ingest}, "quarantine", "export", "-server", e.url, "-suite", "api", "-o", qfile); r.code != 0 {
		t.Fatalf("export: %+v", r)
	}
	if r := e.wrap(1, xmlFlakyFails, "-quarantine", qfile); r.code != 0 {
		t.Errorf("known error: %+v", r)
	}
	if r := e.wrap(1, xmlNewError, "-quarantine", qfile); r.code != 1 || !strings.Contains(r.stderr, "this error is new") {
		t.Errorf("new error: %+v", r)
	}
}

// The test passed on this commit before, so the upload itself proves the new
// error flaky. The build must still fail, and the report must say why.
func TestRunDoesNotLearnFromItself(t *testing.T) {
	e := newWrapperEnv(t)
	idFile := filepath.Join(e.dir, "run-id")
	args := []string{"-server", e.url, "-ingest", "-sha", "same", "-run-id-file", idFile}
	if r := e.wrap(0, `<testsuite><testcase classname="pkg" name="TestFlaky"/></testsuite>`, args...); r.code != 0 {
		t.Fatalf("pass: %+v", r)
	}
	if r := e.wrap(1, xmlNewError, append(args, "-attempt", "2")...); r.code != 1 || !strings.Contains(r.stderr, "this error is new") {
		t.Errorf("first time: %+v", r)
	}
	md := runCLI(t, map[string]string{"FLAKETRAP_TOKEN": e.ingest}, "report", "-server", e.url, "-run-file", idFile, "-format", "markdown")
	if !strings.Contains(md.stdout, "quarantined, but this error is new") {
		t.Errorf("report: %+v", md)
	}
	if r := e.wrap(1, xmlNewError, append(args, "-attempt", "3")...); r.code != 0 {
		t.Errorf("second time: %+v", r)
	}
}

func TestQuarantineAddWarnsWithoutARecordedFailure(t *testing.T) {
	db := testdb.New(t)
	if r := runCLI(t, nil, "ingest", "-db", db, "-suite", "e2e", "-sha", "c1", filepath.Join(e2eDir, "clean.xml")); r.code != 0 {
		t.Fatalf("ingest: %+v", r)
	}
	add := []string{"quarantine", "add", "-db", db, "-suite", "e2e", "-key", "example.com/e2e::TestFlaky"}
	if r := runCLI(t, nil, add...); r.code != 0 || !strings.Contains(r.stderr, "nothing is muted yet") {
		t.Errorf("add: %+v", r)
	}
	if r := runCLI(t, nil, append(add, "-mode", "mute")...); r.code != 0 || r.stderr != "" {
		t.Errorf("add -mode mute: %+v", r)
	}
}

func TestRunIgnoresStaleReports(t *testing.T) {
	e := newWrapperEnv(t)
	stale := filepath.Join(e.dir, "out", "old.xml")
	_ = os.MkdirAll(filepath.Dir(stale), 0o755)
	if err := os.WriteFile(stale, []byte(xmlFlakyFails), 0o644); err != nil {
		t.Fatal(err)
	}
	// Written just before the run, within any timestamp slack.
	recent := time.Now().Add(-time.Second)
	_ = os.Chtimes(stale, recent, recent)
	r := e.wrap(1, "", "-server", e.url)
	if r.code != 1 || !strings.Contains(r.stderr, "no usable JUnit report") {
		t.Fatalf("stale report used: code %d\nstderr: %s", r.code, r.stderr)
	}
}

func TestRunIngestAndMarkdownReport(t *testing.T) {
	e := newWrapperEnv(t)
	idFile := filepath.Join(e.dir, "run-id")
	r := e.wrap(1, xmlFlakyFails, "-server", e.url, "-ingest", "-run-id-file", idFile, "-sha", "abc123", "-pr", "9")
	if r.code != 0 || !strings.Contains(r.stdout, "ingested run") {
		t.Fatalf("code %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	md := runCLI(t, map[string]string{"FLAKETRAP_TOKEN": e.ingest}, "report", "-server", e.url, "-run-file", idFile, "-format", "markdown")
	if md.code != 0 || !strings.Contains(md.stdout, "<!-- flaketrap suite=api variant= -->") ||
		!strings.Contains(md.stdout, "**The only failure is a quarantined test.**") {
		t.Fatalf("code %d\nstdout: %s\nstderr: %s", md.code, md.stdout, md.stderr)
	}
}

func TestRunCommandErrors(t *testing.T) {
	for _, args := range [][]string{
		{"run", "-suite", "api", "--", "true"},
		{"run", "-junit", "x.xml", "--", "true"},
		{"run", "-suite", "api", "-junit", "x.xml"},
	} {
		if r := runCLI(t, nil, args...); r.code != exitUsage {
			t.Errorf("%v: code %d, want usage error", args, r.code)
		}
	}
	r := runCLI(t, nil, "run", "-suite", "api", "-junit", "x.xml", "--", filepath.Join(t.TempDir(), "no-such-binary"))
	if r.code != exitError {
		t.Fatalf("missing command: code %d", r.code)
	}
}

func TestLocalQuarantineAndTokenCommands(t *testing.T) {
	dir := t.TempDir()
	db := testdb.New(t)
	if r := runCLI(t, nil, "ingest", "-db", db, "-suite", "e2e", "-repo", "acme/api", "-sha", "c1", filepath.Join(e2eDir, "flaky.xml")); r.code != 0 {
		t.Fatalf("ingest: %+v", r)
	}
	key := "example.com/e2e::TestFlaky"
	if r := runCLI(t, nil, "quarantine", "add", "-db", db, "-suite", "e2e", "-key", key, "-mode", "skip", "-reason", "race", "-owner", "@me"); r.code != 0 {
		t.Fatalf("add: %+v", r)
	}
	if r := runCLI(t, nil, "quarantine", "list", "-db", db); r.code != 0 || !strings.Contains(r.stdout, key) || !strings.Contains(r.stdout, "race") {
		t.Fatalf("list: %+v", r)
	}
	out := filepath.Join(dir, ".flaketrap", "quarantine.yaml")
	if r := runCLI(t, nil, "quarantine", "export", "-db", db, "-suite", "e2e", "-o", out); r.code != 0 {
		t.Fatalf("export yaml: %+v", r)
	}
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "key: example.com/e2e::TestFlaky") {
		t.Fatalf("yaml = %s", b)
	}
	if r := runCLI(t, nil, "quarantine", "export", "-db", db, "-suite", "e2e", "-format", "go-skip"); r.code != 0 || !strings.Contains(r.stdout, "go test -skip '^TestFlaky$' example.com/e2e") {
		t.Fatalf("export go-skip: %+v", r)
	}
	if r := runCLI(t, nil, "quarantine", "rm", "-db", db, "-suite", "e2e", "-key", key); r.code != 0 {
		t.Fatalf("rm: %+v", r)
	}
	if r := runCLI(t, nil, "quarantine", "rm", "-db", db, "-suite", "e2e", "-key", key); r.code != exitError {
		t.Fatalf("second rm: %+v", r)
	}
	if r := runCLI(t, nil, "quarantine", "add", "-db", db, "-suite", "e2e"); r.code != exitUsage {
		t.Fatalf("add without key: %+v", r)
	}

	tok := runCLI(t, nil, "token", "create", "-db", db, "-scope", "ingest", "-repo", "acme/api", "-name", "ci")
	if tok.code != 0 || !strings.HasPrefix(tok.stdout, "ft_") {
		t.Fatalf("token create: %+v", tok)
	}
	if r := runCLI(t, nil, "token", "create", "-db", db, "-scope", "ingest"); r.code != exitError {
		t.Fatalf("ingest token without repo: %+v", r)
	}
	if r := runCLI(t, nil, "token", "list", "-db", db); r.code != 0 || !strings.Contains(r.stdout, "acme/api") || strings.Contains(r.stdout, "ft_") {
		t.Fatalf("token list: %+v", r)
	}
	if r := runCLI(t, nil, "token", "revoke", "-db", db, "1"); r.code != 0 {
		t.Fatalf("revoke: %+v", r)
	}
	if r := runCLI(t, nil, "token", "frob"); r.code != exitUsage {
		t.Fatalf("unknown subcommand: %+v", r)
	}
	if r := runCLI(t, nil, "migrate", "-db", testdb.New(t)); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
}

func TestMigrateFromSQLite(t *testing.T) {
	from := filepath.Join(t.TempDir(), "ft.db")
	if r := runCLI(t, nil, "token", "create", "-db", from, "-scope", "read"); r.code != 0 {
		t.Fatalf("token create: %+v", r)
	}
	for _, args := range [][]string{
		{"migrate", "-from", from},
		{"migrate", "-from", "postgres://h/d", "-db", "postgres://h/e"},
	} {
		if r := runCLI(t, nil, args...); r.code != exitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	to := testdb.Postgres(t)
	for _, args := range [][]string{{"migrate"}, {"migrate", "-from", from}} {
		r := runCLI(t, map[string]string{"FLAKETRAP_DB": to}, args...)
		if r.code != 0 || !strings.Contains(r.stdout, store.Redact(to)) || strings.Contains(r.stdout+r.stderr, "search_path") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := runCLI(t, nil, "token", "list", "-db", to); !strings.Contains(r.stdout, "read") {
		t.Errorf("the token was not copied: %+v", r)
	}
}

func TestRunHidesTokensFromTheCommand(t *testing.T) {
	e := newWrapperEnv(t)
	t.Setenv("FLAKETRAP_TOKEN", "ft_secret")
	t.Setenv("GH_TOKEN", "ghs_secret")
	t.Setenv("FLAKETRAP_DB", "postgres://ft:s3cret@db/ft")
	t.Setenv("FT_HELPER_ENVCHECK", "1")
	if r := e.wrap(0, xmlAllPass, "-server", e.url); r.code != 0 {
		t.Fatalf("command saw a token: code %d\nstderr: %s", r.code, r.stderr)
	}
}

func TestExportDoesNotTruncateOnBadFormat(t *testing.T) {
	dir := t.TempDir()
	db := testdb.New(t)
	out := filepath.Join(dir, "q.yaml")
	if err := os.WriteFile(out, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runCLI(t, nil, "quarantine", "export", "-db", db, "-suite", "api", "-format", "gotest", "-o", out); r.code == 0 {
		t.Fatal("bad format accepted")
	}
	if b, _ := os.ReadFile(out); string(b) != "keep me" {
		t.Fatalf("file truncated: %q", b)
	}
}

func TestRunMeasuresItsTime(t *testing.T) {
	e := newWrapperEnv(t)
	local := filepath.Join(e.dir, "local.db")
	for _, where := range [][]string{{"-server", e.url}, {"-db", local}} {
		for attempt, failure := range []string{"timeout", ""} {
			r := e.wrap(min(len(failure), 1), xmlSuite(xmlCase("TestA", failure)), append(where, "-ingest",
				"-sha", "abc", "-run-id", "77", "-attempt", strconv.Itoa(attempt+1))...)
			if r.code != min(len(failure), 1) {
				t.Fatalf("%v: %+v", where, r)
			}
		}
	}
	now := start.AddDate(0, 0, 10)
	if _, err := e.st.Rescore(t.Context(), now, score.DefaultConfig(), store.ProtectedBranches(nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateCosts(t.Context(), now, score.DefaultConfig().Window, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := e.st.Statuses(t.Context(), store.Filter{}, now)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(r store.TestStatus) bool { return r.Key == "pkg::TestA" })
	// Its reports have no times, so all of this is the repeated command.
	if c := rows[i]; c.BuildsBroken != 1 || c.LostMS <= 0 || c.LostEstimated {
		t.Errorf("on the server: %+v", *c.Cost)
	}
	r := runCLI(t, nil, "report", "-db", local, "-format", "json", "-state", "all")
	if !strings.Contains(r.stdout, `"builds_broken": 1`) || strings.Contains(r.stdout, `"lost_ms": 0`) || strings.Contains(r.stdout, "lost_estimated") {
		t.Errorf("in a local database: %+v", r)
	}
}
