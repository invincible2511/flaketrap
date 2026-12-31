package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInit(t *testing.T) {
	dir := t.TempDir()
	put := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	run := func(args ...string) result {
		t.Helper()
		return runCLI(t, nil, append([]string{"init", "-dir", dir, "-action-version", "v0.0.7"}, args...)...)
	}
	expect := func(r result, code int, want ...string) {
		t.Helper()
		if r.code != code {
			t.Errorf("exit code %d, want %d: %+v", r.code, code, r)
		}
		for _, w := range want {
			if !strings.Contains(r.stdout+r.stderr, w) {
				t.Errorf("the output lacks %q:\n%s%s", w, r.stdout, r.stderr)
			}
		}
	}

	expect(run(), exitError, "Found no step that runs tests")

	unknown := put(".github/workflows/ci.yml", "jobs:\n  a:\n    steps:\n      - run: make test\n")
	expect(run(), exitError, "line 4, job a: make test: it can run tests", "runners/other/")
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}

	const before = "on: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: npm test\n        working-directory: web\n"
	ci := put(".github/workflows/ci.yml", before)
	nightly := put(".github/workflows/nightly.yaml", "on: push\njobs:\n  a:\n    steps:\n      - run: pytest | tee x\n")
	put("web/package.json", `{"scripts": {"test": "jest"}}`)
	put(".gitlab-ci.yml", "unit:\n  script:\n    - pytest -q\n")
	server := []string{"-server", "https://flaketrap.acme.dev"}

	expect(run(server...), exitOK, "line 6, job test: jest, suite ci",
		"+       - uses: invincible2511/flaketrap@v0.0.7", "+           working-directory: web",
		"line 5, job a: pytest, left as it is: the test command is part of a longer one.",
		"flaketrap run -suite pytest -junit 'reports/*.xml' -ingest -- pytest -q --junitxml=reports/unit.xml",
		"1. Jest needs the package jest-junit", "flaketrap token create -scope ingest", "gh secret set FLAKETRAP_TOKEN",
		"pull-requests: write", "Nothing is changed yet. To change 1 file, run it again with -write.")
	if got, _ := os.ReadFile(ci); string(got) != before {
		t.Fatalf("changed without -write:\n%s", got)
	}
	expect(run(), exitOK, "Without -server the results are not stored")
	expect(run("-server", "http://localhost:8080"), exitOK, "cannot reach a server on localhost")
	expect(run("nightly.yaml"), exitOK, "job a")
	if r := run("nightly.yaml"); strings.Contains(r.stdout, "ci.yml") {
		t.Errorf("looked at more than nightly.yaml:\n%s", r.stdout)
	}

	expect(run(append(server, "-write", "ci.yml")...), exitOK, "Changed 1 file.")
	got, _ := os.ReadFile(ci)
	if !strings.Contains(string(got), "server-url: https://flaketrap.acme.dev\n") {
		t.Errorf("ci.yml is now\n%s", got)
	}
	expect(run("ci.yml"), exitOK, "uses flaketrap already")
	if again, _ := os.ReadFile(nightly); !strings.Contains(string(again), "tee x") {
		t.Errorf("nightly.yaml is now\n%s", again)
	}

	expect(run("other.yml"), exitUsage, "there is no .github/workflows/other.yml")
	expect(run("-server", "flaketrap.acme.dev"), exitUsage, "-server must look like")
	expect(run("-server", "https://me:secret@acme.dev"), exitUsage, "-server must look like")
	expect(run("-action-version", "dev"), exitUsage, "is not a release")
}
