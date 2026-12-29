package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func xmlCase(name, failure string) string {
	if failure != "" {
		failure = "<failure>" + failure + "</failure>"
	}
	return `<testcase classname="pkg" name="` + name + `">` + failure + `</testcase>`
}

func xmlSuite(cases ...string) string {
	return "<testsuite>" + strings.Join(cases, "") + "</testsuite>"
}

// writesReports returns a -rerun command that writes the given reports one
// after the other to the place of the first one, records its arguments, and
// exits with status.
func writesReports(t *testing.T, dir, status string, xmls ...string) string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	d := filepath.ToSlash(dir)
	for i, x := range xmls {
		if err := os.WriteFile(filepath.Join(dir, "next"+string(rune('1'+i))), []byte(x), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return `n=$(cat '` + d + `/count' 2>/dev/null || echo 0); n=$((n+1)); echo $n > '` + d + `/count'
		printf '%s\n' "$@" >> '` + d + `/args'
		[ -f '` + d + `/next'$n ] && cp '` + d + `/next'$n '` + d + `/out/report.xml'
		exit ` + status
}

func TestRerun(t *testing.T) {
	flaky, broken := xmlCase("TestA", "timeout"), xmlCase("TestB", "nil pointer")
	cases := []struct {
		name   string
		first  string
		again  []string
		status string
		flags  []string
		code   int
		stderr string
		args   string
	}{
		{"passes", xmlSuite(xmlCase("TestOK", ""), flaky), []string{xmlSuite(xmlCase("TestA", ""))}, "0", nil,
			0, "1 of 1 failed tests passed when run again", "-run\n^TestA$\npkg\n"},
		{"fails again", xmlSuite(flaky), []string{xmlSuite(flaky)}, "1", nil,
			1, "1 of 1 failing tests are not muted", "-run\n^TestA$\npkg\n"},
		{"one of two passes", xmlSuite(flaky, broken), []string{xmlSuite(xmlCase("TestA", ""), broken)}, "1", nil,
			1, "  pkg::TestB\n", "-run\n^(TestA|TestB)$\npkg\n"},
		{"second attempt passes", xmlSuite(flaky, broken), []string{xmlSuite(xmlCase("TestA", ""), broken), xmlSuite(xmlCase("TestB", ""))}, "0",
			[]string{"-rerun-attempts", "2"}, 0, "2 of 2 failed tests passed", "-run\n^(TestA|TestB)$\npkg\n-run\n^TestB$\npkg\n"},
		{"no new report", xmlSuite(flaky), nil, "0", nil,
			1, "could not run the failed tests again", "-run\n^TestA$\npkg\n"},
		{"crash after the tests", xmlSuite(flaky), []string{xmlSuite(xmlCase("TestA", ""))}, "2", nil,
			1, "failed with status 2 but no test case did", "-run\n^TestA$\npkg\n"},
		{"test missing from the new report", xmlSuite(flaky), []string{xmlSuite(xmlCase("TestOK", ""))}, "0", nil,
			1, "  pkg::TestA\n", "-run\n^TestA$\npkg\n"},
		{"test skipped the second time", xmlSuite(flaky), []string{xmlSuite(`<testcase classname="pkg" name="TestA"><skipped/></testcase>`)}, "0", nil,
			1, "  pkg::TestA\n", "-run\n^TestA$\npkg\n"},
		{"another test fails the second time", xmlSuite(xmlCase("TestOK", ""), flaky), []string{xmlSuite(xmlCase("TestA", ""), xmlCase("TestOK", "oops"))}, "1", nil,
			0, "1 of 1 failed tests passed", "-run\n^TestA$\npkg\n"},
		{"too many failures", xmlSuite(flaky, broken), nil, "0", []string{"-rerun-limit", "1"},
			1, "2 tests failed, more than -rerun-limit 1", ""},
		{"package does not build", xmlSuite(flaky, xmlCase("TestMain", "undefined: x")), []string{xmlSuite(xmlCase("TestA", ""))}, "0", nil,
			1, "cannot run pkg::TestMain on its own", "-run\n^TestA$\npkg\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newWrapperEnv(t)
			script := writesReports(t, e.dir, c.status, c.again...)
			r := e.wrap(1, c.first, append([]string{"-rerun", script, "-rerun-format", "go"}, c.flags...)...)
			if r.code != c.code || !strings.Contains(r.stderr, c.stderr) {
				t.Errorf("code %d, want %d and %q\nstderr: %s", r.code, c.code, c.stderr, r.stderr)
			}
			args, _ := os.ReadFile(filepath.Join(e.dir, "args"))
			if string(args) != c.args {
				t.Errorf("args %q, want %q", args, c.args)
			}
		})
	}
}

// The rerun overwrites the first report, and the server must still see both.
func TestRerunIsRecordedAsFlaky(t *testing.T) {
	e := newWrapperEnv(t)
	idFile := filepath.Join(e.dir, "run-id")
	script := writesReports(t, e.dir, "0", xmlSuite(xmlCase("TestA", "")))
	for _, where := range [][]string{{"-server", e.url}, {"-db", filepath.Join(e.dir, "local.db")}} {
		_ = os.Remove(filepath.Join(e.dir, "count"))
		r := e.wrap(1, xmlSuite(xmlCase("TestOK", ""), xmlCase("TestA", "timeout")),
			append(where, "-ingest", "-run-id-file", idFile, "-sha", "abc", "-rerun", script, "-rerun-format", "go")...)
		if r.code != 0 {
			t.Fatalf("%v: %+v", where, r)
		}
		md := runCLI(t, map[string]string{"FLAKETRAP_TOKEN": e.ingest}, append([]string{"report", "-run-file", idFile, "-format", "markdown"}, where...)...)
		if !strings.Contains(md.stdout, "passed on retry") || !strings.Contains(md.stdout, "TestA") || !strings.Contains(md.stdout, "1/2") {
			t.Errorf("%v: %+v", where, md)
		}
	}
}

func TestRerunLeavesMutedTestsAlone(t *testing.T) {
	e := newWrapperEnv(t)
	script := writesReports(t, e.dir, "0", xmlSuite(xmlCase("TestA", "")))
	r := e.wrap(1, xmlSuite(xmlCase("TestFlaky", "lock timeout"), xmlCase("TestA", "timeout")), "-server", e.url, "-rerun", script, "-rerun-format", "go")
	args, _ := os.ReadFile(filepath.Join(e.dir, "args"))
	if r.code != 0 || string(args) != "-run\n^TestA$\npkg\n" || !strings.Contains(r.stderr, "muted pkg::TestFlaky") {
		t.Errorf("args %q, %+v", args, r)
	}
}

func TestRerunFlags(t *testing.T) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{"must contain", []string{"-rerun", "pytest", "-rerun-format", "pytest"}},
		{"needs -rerun-format", []string{"-rerun", `pytest "$@"`}},
		{"needs -rerun-format", []string{"-rerun", `pytest "$@"`, "-rerun-format", "nose"}},
		{"needs -rerun", []string{"-rerun-format", "pytest"}},
		{"-rerun-attempts", []string{"-rerun", `pytest "$@"`, "-rerun-format", "pytest", "-rerun-attempts", "11"}},
		{"-rerun-limit", []string{"-rerun", `pytest "$@"`, "-rerun-format", "pytest", "-rerun-limit", "0"}},
	} {
		r := runCLI(t, nil, append(append([]string{"run", "-suite", "api", "-junit", "x.xml"}, c.args...), "--", "true")...)
		if r.code != 2 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%v: %+v", c.args, r)
		}
	}
}

func TestRerunPassesNamesThrough(t *testing.T) {
	dir := t.TempDir()
	names := []string{`a'b"$HOME`, "x  y", `back\slash\`, "$(touch hacked)", "`id`", "café*", "-n", ""}
	command := writesReports(t, dir, "0")
	script := filepath.Join(dir, "s.sh")
	if err := os.WriteFile(script, []byte(rerunScript(command, names)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", filepath.ToSlash(script)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "args"))
	if want := strings.Join(names, "\n") + "\n"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
