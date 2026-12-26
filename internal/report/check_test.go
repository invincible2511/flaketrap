package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func checkRequests(t *testing.T, sum store.RunSummary, opt RunOptions) []checkRequest {
	t.Helper()
	var b bytes.Buffer
	if err := WriteRun(&b, "github-check", sum, opt); err != nil {
		t.Fatal(err)
	}
	var out []checkRequest
	sc := bufio.NewScanner(&b)
	sc.Buffer(nil, 10<<20)
	for sc.Scan() {
		var r checkRequest
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %d: %v", len(out)+1, err)
		}
		out = append(out, r)
	}
	return out
}

func TestCheckRun(t *testing.T) {
	sum := summary()
	sum.Tests[0].Message = "lock timeout\n    store_test.go:42: held"
	sum.Tests[1].Message = "/w/repo/pkg/broken_test.go:7: boom"
	sum.Tests[3].File = "pkg/retry_test.go"
	opt := RunOptions{BaseURL: "https://ft.example/", HeadSHA: "feed", Checkout: Checkout{
		Root: "/w/repo", Files: []string{"pkg/store_test.go", "pkg/broken_test.go", "pkg/retry_test.go"}}}
	reqs := checkRequests(t, sum, opt)
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Name != "flaketrap: api (linux)" || r.HeadSHA != "feed" || r.ExternalID != "7" || r.Status != "completed" ||
		r.Conclusion != "failure" || r.DetailsURL != "https://ft.example/runs/7" {
		t.Errorf("request = %+v", r)
	}
	if r.Output.Title != "2 of 3 failures not quarantined" || strings.Contains(r.Output.Summary, "<!--") || !strings.Contains(r.Output.Summary, "pkg::TestBroken") {
		t.Errorf("output = %q\n%s", r.Output.Title, r.Output.Summary)
	}
	var got []string
	for _, a := range r.Output.Annotations {
		got = append(got, fmt.Sprintf("%s %s:%d-%d %s", a.Level, a.Path, a.StartLine, a.EndLine, a.Title))
		if a.Message == "" {
			t.Errorf("annotation without a message: %+v", a)
		}
	}
	want := []string{
		"failure pkg/broken_test.go:7-7 pkg::TestBroken",
		"warning pkg/store_test.go:42-42 pkg::TestMuted",
		"notice pkg/retry_test.go:1-1 pkg::TestRetry",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("annotations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCheckRunVerdict(t *testing.T) {
	muted := store.RunTest{Key: "p::A", Outcome: "failed", State: score.Flaky, Quarantined: "mute"}
	open := store.RunTest{Key: "p::B", Outcome: "failed"}
	retried := store.RunTest{Key: "p::C", Outcome: "passed", FailedAttempts: 1}
	code := func(n int) *int { return &n }
	for _, c := range []struct {
		name       string
		tests      []store.RunTest
		exit       *int
		conclusion string
		title      string
	}{
		{"clean", nil, nil, "success", "No test failed"},
		{"retried", []store.RunTest{retried}, nil, "success", "No test failed, 1 passed on retry"},
		{"muted", []store.RunTest{muted}, nil, "success", "Every failure is quarantined (1)"},
		{"open", []store.RunTest{muted, open}, nil, "failure", "1 of 2 failures not quarantined"},
		{"muted by run", []store.RunTest{muted}, code(0), "success", "Every failure is quarantined (1)"},
		{"build error", nil, code(2), "failure", "Test command exited with status 2"},
		{"crash after a muted failure", []store.RunTest{muted}, code(1), "failure", "Test command exited with status 1"},
		{"step ignores failures", []store.RunTest{open}, code(0), "success", "1 of 1 failures not quarantined"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sum := store.RunSummary{Run: store.RunInfo{ID: 1, Suite: "s", SHA: "abc"}, Tests: c.tests}
			r := checkRequests(t, sum, RunOptions{ExitCode: c.exit})[0]
			if r.Conclusion != c.conclusion || r.Output.Title != c.title || r.HeadSHA != "abc" {
				t.Errorf("got %s %q at %s, want %s %q", r.Conclusion, r.Output.Title, r.HeadSHA, c.conclusion, c.title)
			}
		})
	}
	if err := WriteRun(&bytes.Buffer{}, "github-check", store.RunSummary{}, RunOptions{}); err == nil {
		t.Error("a check run without a commit was accepted")
	}
}

func TestCheckRunLimits(t *testing.T) {
	sum := store.RunSummary{Run: store.RunInfo{ID: 1, Suite: "s", SHA: "abc"}}
	for i := range 130 {
		sum.Tests = append(sum.Tests, store.RunTest{TestID: int64(i), Key: fmt.Sprintf("p::T%d%s", i, strings.Repeat("é", 600)),
			Outcome: "failed", Attempts: 1, FailedAttempts: 1, Message: "p/a_test.go:3: x"})
	}
	reqs := checkRequests(t, sum, RunOptions{Checkout: Checkout{Files: []string{"p/a_test.go"}}})
	if len(reqs) != 2 || len(reqs[0].Output.Annotations) != 50 || len(reqs[1].Output.Annotations) != 50 {
		t.Fatalf("%d requests", len(reqs))
	}
	if reqs[1].HeadSHA != "" || reqs[1].Output.Title == "" || reqs[1].Output.Summary == "" {
		t.Errorf("update = %+v", reqs[1])
	}
	s := reqs[0].Output.Summary
	if n := len(s); n > 65535 {
		t.Errorf("summary is %d bytes", n)
	}
	if !strings.Contains(s, "more tests are not shown") || !strings.Contains(s, "The first 100 tests are annotated; 30 more are not.") {
		t.Errorf("summary does not say what it left out:\n%s", s[len(s)-300:])
	}
	if n := len([]rune(reqs[0].Output.Annotations[0].Title)); n > 255 {
		t.Errorf("title has %d characters", n)
	}
}

// The messages are shaped like those in testdata/junit.
func TestLocate(t *testing.T) {
	co := Checkout{Root: `C:\w\repo`, Dir: "py/", Files: []string{
		"calc/calc.go", "calc/calc_test.go", "store/calc_test.go",
		"index.js", "web/build/index.js", "web/tests/math.test.js",
		"py/tests/test_a.py", "other/tests/test_a.py", "py/app.py",
		"a/src/test/java/sample/RetryTest.java", "b/src/test/java/other/RetryTest.java", "a/src/main/java/sample/Calc.java",
		"net/CalculatorTests.cs", "spec/calculator_spec.rb",
		"py/util_test.go", "py/store/util_test.go", "http/server.go", "http/server_test.go", "utils/helpers.py",
	}}
	l := newLocator(co)
	for _, c := range []struct {
		name string
		test store.RunTest
		want string
	}{
		{"go, package picks the file", store.RunTest{Key: "github.com/acme/x/store::TestA", Message: "calc_test.go:13: got 1"}, "store/calc_test.go:13"},
		{"go, test file before helper", store.RunTest{Key: "github.com/acme/x/calc::TestA", Message: "calc.go:3 +0x1\ncalc_test.go:13"}, "calc/calc.go:3"},
		{"go, unclear", store.RunTest{Key: "x::TestA", Message: "calc_test.go:13: got 1"}, ""},
		{"go, package before the working directory", store.RunTest{Key: "acme/py/store::TestA", Message: "util_test.go:12: boom"}, "py/store/util_test.go:12"},
		{"go, package is the working directory", store.RunTest{Key: "acme/py::TestA", Message: "util_test.go:12: boom"}, "py/util_test.go:12"},
		{"go, standard library", store.RunTest{Key: "acme/http::TestX", Message: "/usr/local/go/src/net/http/server.go:2136 +0x1\n/w/repo/http/server_test.go:9 +0x2"}, "http/server_test.go:9"},
		{"go, standard library elsewhere", store.RunTest{Key: "acme/http::TestX", Message: "/home/me/sdk/src/net/http/server.go:2136 +0x1\n/w/repo/http/server_test.go:9 +0x2"}, "http/server_test.go:9"},
		{"python dependency", store.RunTest{Key: "x::y", Message: "/venv/lib/python3.12/site-packages/django/utils/helpers.py:99"}, ""},
		{"java, own class", store.RunTest{Key: "sample.RetryTest::x()", Message: "at org.junit.Assert.java:89\nat sample.Calc.add(Calc.java:9)\nat sample.RetryTest.x(RetryTest.java:29)"}, "a/src/test/java/sample/RetryTest.java:29"},
		{"java, nested class", store.RunTest{Key: "other.RetryTest$Inner::x()", Message: "(RetryTest.java:5)"}, "b/src/test/java/other/RetryTest.java:5"},
		{"pytest, working directory", store.RunTest{Key: "tests.test_a::test_x", File: "tests/test_a.py", Message: "app.py:4: in f\ntests\\test_a.py:46: AssertionError"}, "py/tests/test_a.py:46"},
		{"python traceback", store.RunTest{Key: "tests.test_a::test_x", Message: `File "C:\w\repo\py\tests\test_a.py", line 17, in test_x`}, "py/tests/test_a.py:17"},
		{"file without a line", store.RunTest{Key: "x::y", File: "web/tests/math.test.js", Message: "boom"}, "web/tests/math.test.js:1"},
		{"dependency is not ours", store.RunTest{Key: "x::y", Message: `at C:\w\repo\web\node_modules\jest\build\index.js:315:3`}, ""},
		{"dependency outside the tree", store.RunTest{Key: "x::y", Message: `at /usr/lib/node/index.js:315:3`}, ""},
		{"container path", store.RunTest{Key: "x::y", Message: `at Object.<anonymous> (/app/web/tests/math.test.js:5:19)`}, "web/tests/math.test.js:5"},
		{"dotnet", store.RunTest{Key: "S.CalculatorTests::Add", Message: `in /app/net/CalculatorTests.cs:line 28`}, "net/CalculatorTests.cs:28"},
		{"rspec", store.RunTest{Key: "spec.calculator_spec::adds", File: "spec/calculator_spec.rb", Message: `# ./spec/calculator_spec.rb:12:in 'block'`}, "spec/calculator_spec.rb:12"},
		{"host and port", store.RunTest{Key: "x::y", Message: "dial example.com:443: refused"}, ""},
		{"line zero", store.RunTest{Key: "x::y", Message: "index.js:0"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ""
			if f, n, ok := l.find(c.test); ok {
				got = fmt.Sprintf("%s:%d", f, n)
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
