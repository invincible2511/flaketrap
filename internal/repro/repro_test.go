package repro

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

// detail is a test that failed 1 attempt in 10, for 100 ms each.
func detail(runner, classname, name, file string) store.TestDetail {
	d := store.TestDetail{Classname: classname, Name: name, File: file, Runners: strings.Split(runner, ",")}
	for i := range 20 {
		h := store.HistoryEntry{SHA: strings.Repeat("f", 40), Outcome: "passed", Attempts: 1, DurationMS: 100}
		if i == 3 || i == 9 {
			h.Outcome, h.FailedAttempts = "failed", 1
		}
		if i == 3 {
			h.SHA = sha
		}
		d.History = append(d.History, h)
	}
	return d
}

func TestCommands(t *testing.T) {
	for _, c := range []struct{ runner, classname, name, file, want string }{
		{"go", "example.com/api/store", "TestLock/two owners", "", `go test -failfast -count=29 -run '^TestLock$' example.com/api/store`},
		{"playwright", "login.spec.ts", "admin › it's fine", "", `npx playwright test -x --retries=0 --repeat-each=29 '--grep=(?:^| )login\.spec\.ts admin it'\''s fine(?: @\S+)*$'`},
		{"pytest", "tests.test_api.TestLock", "test_two[a b]", "", `for i in $(seq 29); do pytest 'tests/test_api.py::TestLock::test_two[a b]' || break; done`},
		{"pytest", "tests.test_api.LockTests", "test_two", "", `for i in $(seq 29); do pytest tests/test_api.py::LockTests::test_two || break; done`},
		{"jest", "", "cart adds", "src/cart.test.ts", `for i in $(seq 29); do npx jest '--testNamePattern=^cart adds$' --runTestsByPath src/cart.test.ts || break; done`},
		{"vitest", "src/cart.test.ts", "cart > adds", "", `for i in $(seq 29); do npx vitest run --retry=0 '--testNamePattern=^cart(?: > | )adds$' src/cart.test.ts || break; done`},
		{"surefire", "com.acme.CartTest", "adds", "", `for i in $(seq 29); do mvn test -Dsurefire.rerunFailingTestsCount=0 -Dsurefire.failIfNoSpecifiedTests=false '-Dtest=com.acme.CartTest#adds' || break; done`},
		{"gradle", "com.acme.CartTest", "adds()", "", `for i in $(seq 29); do ./gradlew test --rerun --tests com.acme.CartTest.adds || break; done`},
		{"dotnet", "Acme.CartTests", "Acme.CartTests.Adds", "", `for i in $(seq 29); do dotnet test --filter FullyQualifiedName=Acme.CartTests.Adds || break; done`},
		{"rspec", "spec.cart_spec", "Cart adds", "./spec/cart_spec.rb", `for i in $(seq 29); do bundle exec rspec --example 'Cart adds' ./spec/cart_spec.rb || break; done`},
		{"cypress", "", "cart adds", "cypress/e2e/cart.cy.js", `for i in $(seq 29); do npx cypress run --config retries=0 --spec cypress/e2e/cart.cy.js || break; done`},
	} {
		p := For(detail(c.runner, c.classname, c.name, c.file))
		if p == nil {
			t.Errorf("%s: no plan", c.runner)
			continue
		}
		if len(p.Commands) != 1 || p.Commands[0].Command != c.want {
			t.Errorf("%s:\n got %+v\nwant %s", c.runner, p.Commands, c.want)
		}
		if p.SHA != sha || !strings.Contains(p.Checkout, sha) || p.Failed != 2 || p.Attempts != 20 || p.Certainty != 95 || p.TestTimeMS != 2900 {
			t.Errorf("%s: plan = %+v", c.runner, p)
		}
	}
}

func TestNoCommand(t *testing.T) {
	ok := func() store.TestDetail { return detail("go", "example.com/a", "TestA", "") }
	never := ok()
	for i := range never.History {
		never.History[i].FailedAttempts = 0
	}
	for name, d := range map[string]store.TestDetail{
		"never failed":     never,
		"unknown runner":   detail("", "example.com/a", "TestA", ""),
		"option":           detail("go", "-exec=evil", "TestA", ""),
		"no file":          detail("pytest", "", "test_a", ""),
		"argument file":    detail("pytest", "", "test_a", "@evil.py"),
		"line break":       detail("jest", "", "a\nrm -rf x", ""),
		"hidden direction": detail("jest", "", "a \u202e b", ""),
		"terminal escape":  detail("jest", "", "a \x1b[2K b", ""),
		"suite error":      detail("go", "example.com/a", junit.SuiteErrorName, ""),
	} {
		if p := For(d); p != nil {
			t.Errorf("%s: %+v, want nothing", name, p)
		}
	}
}

func TestSeveralRunners(t *testing.T) {
	for _, c := range []struct {
		d    store.TestDetail
		want []string
	}{
		{detail("go,playwright,pytest", "example.com/api/store", "TestLock", ""), []string{"go"}},
		{detail("go,playwright", "login.spec.ts", "TestLogin", ""), []string{"playwright"}},
		{detail("go,pytest", "tests.test_a", "test_a", "tests/test_a.py"), []string{"pytest"}},
		{detail("gradle,surefire", "com.acme.CartTest", "adds", ""), []string{"gradle", "surefire"}},
	} {
		var got []string
		if p := For(c.d); p != nil {
			for _, x := range p.Commands {
				got = append(got, x.Runner)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s %s: runners %v, want %v", c.d.Classname, c.d.Name, got, c.want)
		}
	}
}

func TestRuns(t *testing.T) {
	for _, c := range []struct {
		rate       float64
		n, percent int
	}{{1, 10, 100}, {0.5, 10, 99}, {0.2, 14, 95}, {0.05, 59, 95}, {0.01, 299, 95}, {0.001, 1000, 63}} {
		if n, p := runs(c.rate); n != c.n || p != c.percent {
			t.Errorf("runs(%v) = %d, %d; want %d, %d", c.rate, n, p, c.n, c.percent)
		}
	}
}

func TestOnlyTheVariantThatFails(t *testing.T) {
	d := detail("go", "example.com/a", "TestA", "")
	for i := range d.History {
		if d.History[i].Variant = "linux"; i%2 == 1 {
			d.History[i].Variant = "windows"
		}
	}
	if p := For(d); p.Variant != "windows" || p.Failed != 2 || p.Attempts != 10 {
		t.Errorf("plan = %+v, want 2 of 10 on windows", p)
	}
}

func TestLongTestsGetMoreTime(t *testing.T) {
	d := detail("go", "example.com/a", "TestA", "")
	for i := range d.History {
		d.History[i].DurationMS = 20_000
	}
	if c := For(d).Commands[0].Command; !strings.Contains(c, " -timeout=27m ") {
		t.Errorf("command = %s", c)
	}
}

// The shell must hand a hostile name to the runner as one argument and run
// nothing in it.
func TestShellRunsNothingInNames(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	name := "a'; touch hacked; echo '$(touch hacked) `touch hacked` \\"
	c := For(detail("jest", "", name, "")).Commands[0].Command
	cmd := exec.Command(sh, "-c", `npx() { printf '%s\n' "$#"; }; `+c)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(strings.ReplaceAll(string(out), "2\n", "")) != "" {
		t.Errorf("output %q, %v; want 2 arguments each time", out, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) > 0 {
		t.Errorf("the command made %v", left)
	}
}

func TestCommitOfAnImportedPullRequest(t *testing.T) {
	d := detail("go", "example.com/a", "TestA", "")
	d.History[3].SHA = sha + "-run123"
	if p := For(d); p == nil || p.SHA != sha || !strings.HasSuffix(p.Checkout, " "+sha) {
		t.Errorf("plan = %+v", p)
	}
}
