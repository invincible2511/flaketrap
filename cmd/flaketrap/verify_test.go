package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/junit"
)

func TestVerify(t *testing.T) {
	pass, fail := xmlSuite(xmlCase("TestA", "")), xmlSuite(xmlCase("TestA", "timeout after 3s"))
	other := xmlSuite(xmlCase("TestA", ""), xmlCase("TestB", "unrelated"))
	key := []string{"-test", "pkg::TestA", "-format", "go"}
	for _, c := range []struct {
		name   string
		flags  []string
		status string
		xmls   []string
		code   int
		stdout string
		stderr string
	}{
		{"always passes", key, "0", []string{pass, pass, pass}, 0, "pkg::TestA passed in all 3 runs.\n", "...\n"},
		{"fails once", key, "0", []string{pass, fail, pass}, 1, "pkg::TestA failed in 1 of 3 runs (33%).\n\n1 x pkg::TestA\n    timeout after 3s\n", ".F.\n"},
		{"same error twice", key, "0", []string{fail, pass, strings.ReplaceAll(fail, "3s", "4s")}, 1, "\n2 x pkg::TestA\n", "F.F\n"},
		{"stops at the first failure", append([]string{"-fail-fast"}, key...), "0", []string{pass, fail, pass}, 1, "failed in 1 of 2 runs (50%)", ".F\n"},
		{"another test fails", key, "1", []string{other, other, other}, 0, "passed in all 3 runs", "...\n"},
		{"all tests count without a key", nil, "1", []string{other, other, other}, 1, "The command failed in 3 of 3 runs (100%).\n\n3 x pkg::TestB\n", "FFF\n"},
		{"the runner's own retry", key, "0", []string{pass, xmlSuite(xmlCase("TestA", "timeout"), xmlCase("TestA", "")), pass}, 1, "failed in 1 of 3 runs", ".F.\n"},
		{"wrong key", []string{"-test", "pkg::TestZ", "-format", "go"}, "0", []string{pass}, 1, "", "no result for pkg::TestZ"},
		{"no report at first", key, "3", nil, 1, "", "no files match"},
		{"no report later", key, "0", []string{pass}, 1, "failed in 2 of 3 runs (67%).\n\n2 x no result\n    no report matching", ".FF\n"},
		{"crash without a failed test", key, "7", []string{pass}, 1, "", "failed with status 7 but no test did"},
		{"skipped", key, "0", []string{xmlSuite(`<testcase classname="pkg" name="TestA"><skipped/></testcase>`)}, 1, "", "no result for pkg::TestA"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "out"), 0o755); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(dir, "cmd.sh")
			if err := os.WriteFile(script, []byte("echo noise\n"+writesReports(t, dir, c.status, c.xmls...)), 0o644); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"verify", "-times", "3", "-junit", filepath.Join(dir, "out", "*.xml")}, c.flags...)
			r := runCLI(t, nil, append(args, "--", "sh", filepath.ToSlash(script))...)
			if r.code != c.code || !strings.Contains(r.stdout, c.stdout) || !strings.Contains(r.stderr, c.stderr) {
				t.Errorf("code %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
			}
			// The command's own output helps only when nothing worked.
			if noisy := strings.Contains(r.stderr, "noise"); noisy != (c.stdout == "") {
				t.Errorf("output of the command shown: %v\nstderr: %s", noisy, r.stderr)
			}
			if c.flags == nil {
				return
			}
			if got, _ := os.ReadFile(filepath.Join(dir, "args")); !strings.HasPrefix(string(got), "-count=1\n-run\n^Test") {
				t.Errorf("args %q", got)
			}
		})
	}
}

func TestVerifyFlags(t *testing.T) {
	for want, args := range map[string][]string{
		"-junit is required": {"--", "true"},
		"no command":         {"-junit", "x"},
		"go together":        {"-junit", "x", "-test", "a::b", "--", "true"},
		"must be one of":     {"-junit", "x", "-test", "a::b", "-format", "nose", "--", "true"},
		"is not a test key":  {"-junit", "x", "-test", "TestA", "-format", "go", "--", "true"},
		"-times must be":     {"-junit", "x", "-times", "0", "--", "true"},
	} {
		if r := runCLI(t, nil, append([]string{"verify"}, args...)...); r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

func TestTestFromKey(t *testing.T) {
	for key, want := range map[string]junit.Result{
		"ex.com/a::TestX/sub::y":                 {Classname: "ex.com/a", Name: "TestX/sub::y"},
		"tests/a.test.js::math adds":             {Classname: "tests/a.test.js", File: "tests/a.test.js", Name: "math adds"},
		"sample.BasicsTest::adds (tests/B.java)": {Classname: "sample.BasicsTest", Name: "adds", File: "tests/B.java"},
		"a.B::sums (1.5)":                        {Classname: "a.B", Name: "sums (1.5)"},
	} {
		got, ok := testFromKey(key)
		if !ok || got != want {
			t.Errorf("%s: %+v", key, got)
		}
	}
}

func TestWouldHaveFailed(t *testing.T) {
	for runs, want := range map[int]int{1: 1, 29: 10, 50: 17, 59: 20, 299: 100} {
		if got := wouldHaveFailed(runs); got != want {
			t.Errorf("%d runs: 1 in %d, want 1 in %d", runs, got, want)
		}
	}
}
