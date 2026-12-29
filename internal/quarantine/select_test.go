package quarantine

import (
	"slices"
	"testing"

	"github.com/invincible2511/flaketrap/internal/junit"
)

func TestSelect(t *testing.T) {
	res := func(class, name, file string) junit.Result {
		return junit.Result{Classname: class, Name: name, File: file}
	}
	for _, c := range []struct {
		name, format string
		tests        []junit.Result
		want         []string
		left         int
	}{
		{"go subtests run with their parent", "go", []junit.Result{res("ex.com/a", "TestX/sub one", ""), res("ex.com/a", "TestX", ""), res("ex.com/b", "TestY", "")},
			[]string{"-count=1", "-run", "^(TestX|TestY)$", "ex.com/a", "ex.com/b"}, 0},
		{"go crash", "go", []junit.Result{{Classname: "ex.com/a", Name: "TestX", Crashed: true}, res("ex.com/b", "TestY", "")},
			[]string{"-count=1", "ex.com/a", "ex.com/b"}, 0},
		{"go build failures", "go", []junit.Result{res("ex.com/a", "TestMain", ""), res("ex.com/a", "[build failed]", "")}, nil, 2},
		{"pytest", "pytest", []junit.Result{res("tests.test_a.TestB", "test_c[x y]", "")}, []string{"tests/test_a.py::TestB::test_c[x y]"}, 0},
		{"jest", "jest", []junit.Result{res("", "math adds (1+1)", "tests/math.test.js")},
			[]string{`--testNamePattern=^math adds \(1\+1\)$`}, 0},
		{"jest, two tests", "jest", []junit.Result{res("", "a", "x.js"), res("", "b", "")}, []string{"--testNamePattern=^(?:a|b)$"}, 0},
		{"vitest", "vitest", []junit.Result{res("tests/math.test.ts", "math > adds", "")},
			[]string{"--testNamePattern=^math(?: > | )adds$", "tests/math.test.ts"}, 0},
		{"vitest with another classname", "vitest", []junit.Result{res("math", "adds", "")}, []string{"--testNamePattern=^adds$"}, 0},
		{"playwright", "playwright", []junit.Result{res("math.spec.js", "math › adds", "")}, []string{`--grep=(?:^| )math\.spec\.js math adds(?: @\S+)*$`}, 0},
		{"surefire", "surefire", []junit.Result{res("a.B", "sums(int)[1]", ""), res("a.B", "sums(int)[2]", ""), res("a.C", "adds", "")},
			[]string{"-Dtest=a.B#sums,a.C#adds"}, 0},
		{"a display name selects the class", "gradle", []junit.Result{res("a.B", "[1] 1, 2", ""), res("a.B", "adds()", ""), res("a.C$In", "adds()", "")},
			[]string{"--rerun", "--tests", "a.B", "--tests", "a.C$In.adds"}, 0},
		{"java suite name", "surefire", []junit.Result{res("Some suite", "x", "")}, nil, 1},
		{"dotnet", "dotnet", []junit.Result{res("N.T", "Sums(a: 1, b: 2)", ""), res("N.T", "T.Adds", ""), res("N.U", "handles café input", "")},
			[]string{"--filter", "FullyQualifiedName=N.T.Adds|FullyQualifiedName=N.T.Sums|FullyQualifiedName~N.U."}, 0},
		{"rspec", "rspec", []junit.Result{res("spec.a_spec", "A#b works", "spec/a_spec.rb")}, []string{"--example", "A#b works", "spec/a_spec.rb"}, 0},
		{"cypress runs whole files", "cypress", []junit.Result{res("", "a", "e2e/a.cy.js"), res("", "b", "e2e/a.cy.js"), res("", "c", "")}, []string{"--spec", "e2e/a.cy.js"}, 1},
		{"suite error", "pytest", []junit.Result{res("tests.test_a", junit.SuiteErrorName, "")}, nil, 1},
	} {
		got, left, err := Select(c.format, c.tests)
		if err != nil || !slices.Equal(got, c.want) || len(left) != c.left {
			t.Errorf("%s: %q, %d left, %v; want %q, %d left", c.name, got, len(left), err, c.want, c.left)
		}
	}
	if _, _, err := Select("nose", nil); err == nil {
		t.Error("unknown format accepted")
	}
}
