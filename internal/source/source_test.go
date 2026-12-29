package source

import (
	"fmt"
	"testing"
)

type failed struct{ Key, File, Message string }

// The messages are shaped like those in testdata/junit.
func TestFailure(t *testing.T) {
	co := Checkout{Root: `C:\w\repo`, Dir: "py/", Files: []string{
		"calc/calc.go", "calc/calc_test.go", "store/calc_test.go",
		"index.js", "web/build/index.js", "web/tests/math.test.js",
		"py/tests/test_a.py", "other/tests/test_a.py", "py/app.py",
		"a/src/test/java/sample/RetryTest.java", "b/src/test/java/other/RetryTest.java", "a/src/main/java/sample/Calc.java",
		"net/CalculatorTests.cs", "spec/calculator_spec.rb",
		"py/util_test.go", "py/store/util_test.go", "http/server.go", "http/server_test.go", "utils/helpers.py",
	}}
	l := NewLocator(co)
	for _, c := range []struct {
		name string
		test failed
		want string
	}{
		{"go, package picks the file", failed{Key: "github.com/acme/x/store::TestA", Message: "calc_test.go:13: got 1"}, "store/calc_test.go:13"},
		{"go, test file before helper", failed{Key: "github.com/acme/x/calc::TestA", Message: "calc.go:3 +0x1\ncalc_test.go:13"}, "calc/calc.go:3"},
		{"go, unclear", failed{Key: "x::TestA", Message: "calc_test.go:13: got 1"}, ""},
		{"go, package before the working directory", failed{Key: "acme/py/store::TestA", Message: "util_test.go:12: boom"}, "py/store/util_test.go:12"},
		{"go, package is the working directory", failed{Key: "acme/py::TestA", Message: "util_test.go:12: boom"}, "py/util_test.go:12"},
		{"go, standard library", failed{Key: "acme/http::TestX", Message: "/usr/local/go/src/net/http/server.go:2136 +0x1\n/w/repo/http/server_test.go:9 +0x2"}, "http/server_test.go:9"},
		{"go, standard library elsewhere", failed{Key: "acme/http::TestX", Message: "/home/me/sdk/src/net/http/server.go:2136 +0x1\n/w/repo/http/server_test.go:9 +0x2"}, "http/server_test.go:9"},
		{"python dependency", failed{Key: "x::y", Message: "/venv/lib/python3.12/site-packages/django/utils/helpers.py:99"}, ""},
		{"java, own class", failed{Key: "sample.RetryTest::x()", Message: "at org.junit.Assert.java:89\nat sample.Calc.add(Calc.java:9)\nat sample.RetryTest.x(RetryTest.java:29)"}, "a/src/test/java/sample/RetryTest.java:29"},
		{"java, nested class", failed{Key: "other.RetryTest$Inner::x()", Message: "(RetryTest.java:5)"}, "b/src/test/java/other/RetryTest.java:5"},
		{"pytest, working directory", failed{Key: "tests.test_a::test_x", File: "tests/test_a.py", Message: "app.py:4: in f\ntests\\test_a.py:46: AssertionError"}, "py/tests/test_a.py:46"},
		{"python traceback", failed{Key: "tests.test_a::test_x", Message: `File "C:\w\repo\py\tests\test_a.py", line 17, in test_x`}, "py/tests/test_a.py:17"},
		{"file without a line", failed{Key: "x::y", File: "web/tests/math.test.js", Message: "boom"}, "web/tests/math.test.js:1"},
		{"dependency is not ours", failed{Key: "x::y", Message: `at C:\w\repo\web\node_modules\jest\build\index.js:315:3`}, ""},
		{"dependency outside the tree", failed{Key: "x::y", Message: `at /usr/lib/node/index.js:315:3`}, ""},
		{"container path", failed{Key: "x::y", Message: `at Object.<anonymous> (/app/web/tests/math.test.js:5:19)`}, "web/tests/math.test.js:5"},
		{"dotnet", failed{Key: "S.CalculatorTests::Add", Message: `in /app/net/CalculatorTests.cs:line 28`}, "net/CalculatorTests.cs:28"},
		{"rspec", failed{Key: "spec.calculator_spec::adds", File: "spec/calculator_spec.rb", Message: `# ./spec/calculator_spec.rb:12:in 'block'`}, "spec/calculator_spec.rb:12"},
		{"host and port", failed{Key: "x::y", Message: "dial example.com:443: refused"}, ""},
		{"line zero", failed{Key: "x::y", Message: "index.js:0"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ""
			if f, n, ok := l.Failure(c.test.File, c.test.Key, c.test.Message); ok {
				got = fmt.Sprintf("%s:%d", f, n)
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
