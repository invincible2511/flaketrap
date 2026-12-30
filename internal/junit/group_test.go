package junit

import (
	"strings"
	"testing"
)

func TestErrorID(t *testing.T) {
	type failure struct{ name, message string }
	const javaFrames = "\n\tat org.junit.jupiter.api.AssertionUtils.fail(AssertionUtils.java:39)\n\tat "
	for _, c := range []struct {
		name string
		a, b failure
		same bool
	}{
		{"one timeout in two Go tests",
			failure{"TestLock", "=== RUN   TestLock\n    lock_test.go:41: timed out waiting for lock after 1.5s\n--- FAIL: TestLock (1.50s)"},
			failure{"TestUnlock", "=== RUN   TestUnlock\n    unlock_test.go:9: timed out waiting for lock after 950ms\n--- FAIL: TestUnlock (0.95s)"}, true},
		{"two different timeouts",
			failure{"TestLock", "    lock_test.go:41: timed out waiting for lock"},
			failure{"TestPay", "    pay_test.go:41: timed out waiting for the payment"}, false},
		{"a refused connection in Java, from different places",
			failure{"loads", "java.net.ConnectException: Connection refused\n\tat java.base/sun.nio.ch.Net.connect(Net.java:1)\n\tat com.acme.PayTest.loads(PayTest.java:12)"},
			failure{"saves", "java.net.ConnectException: Connection refused\n\tat java.base/sun.nio.ch.Net.connect(Net.java:1)\n\tat com.acme.UserTest.saves(UserTest.java:99)"}, true},
		{"equal comparisons in different Java tests",
			failure{"adds", "expected: <1> but was: <2>" + javaFrames + "com.acme.MathTest.adds(MathTest.java:3)"},
			failure{"saves", "expected: <4> but was: <5>" + javaFrames + "com.acme.UserTest.saves(UserTest.java:7)"}, false},
		{"equal comparisons in one Java helper",
			failure{"adds", "expected: <200> but was: <404>" + javaFrames + "com.acme.Http.ok(Http.java:3)\n\tat com.acme.MathTest.adds(MathTest.java:3)"},
			failure{"saves", "expected: <200> but was: <500>" + javaFrames + "com.acme.Http.ok(Http.java:3)\n\tat com.acme.UserTest.saves(UserTest.java:7)"}, true},
		{"a nil pointer in different functions",
			failure{"TestA", "panic: runtime error: invalid memory address or nil pointer dereference\n\ngoroutine 7 [running]:\nexample.com/a.Load(0x0)\n\t/src/a.go:3 +0x1\n"},
			failure{"TestB", "panic: runtime error: invalid memory address or nil pointer dereference\n\ngoroutine 9 [running]:\nexample.com/b.Save(0x0)\n\t/src/b.go:3 +0x1\n"}, false},
		{"testify names the test",
			failure{"TestA", "    a_test.go:3: \n        \tError Trace:\t/src/a_test.go:3\n        \tError:      \tReceived unexpected error:\n        \t            \tdial tcp 10.0.0.1:5432: connect: connection refused\n        \tTest:       \tTestA"},
			failure{"TestB", "    b_test.go:9: \n        \tError Trace:\t/src/b_test.go:9\n        \tError:      \tReceived unexpected error:\n        \t            \tdial tcp 10.0.0.9:5432: connect: connection refused\n        \tTest:       \tTestB"}, true},
		{"Playwright names the test",
			failure{"math › adds", "  [chromium] › math.spec.js:4:3 › math › adds ─────\n\n    Test timeout of 30000ms exceeded."},
			failure{"math › takes", "  [webkit] › math.spec.js:9:3 › math › takes ─────\n\n    Test timeout of 30000ms exceeded."}, true},
		{"pytest shows the source",
			failure{"test_a", "def test_a():\n>       load(1)\nE       psycopg.OperationalError: connection to server at \"10.0.0.1\" failed: FATAL: too many clients already"},
			failure{"test_b", "def test_b():\n>       save(1)\nE       psycopg.OperationalError: connection to server at \"10.0.0.2\" failed: FATAL: too many clients already"}, true},
		{"Cypress misses one element",
			failure{"a saves", "AssertionError: Timed out retrying after 4000ms: Expected to find element: `#save`, but never found it.\n    at Context.eval (webpack:///./cypress/e2e/a.cy.js:4:7)"},
			failure{"b saves", "AssertionError: Timed out retrying after 9000ms: Expected to find element: `#save`, but never found it.\n    at Context.eval (webpack:///./cypress/e2e/b.cy.js:8:7)"}, true},
		{"an ordinary error with enough words",
			failure{"test_a", "E       acme.errors.ConfigError: the fixture directory was not created"},
			failure{"test_b", "E       acme.errors.ConfigError: the fixture directory was not created"}, true},
		{"undefined in different files, in Vitest",
			failure{"a", "TypeError: Cannot read properties of undefined (reading 'id')\n ❯ total src/cart.ts:12:5\n ❯ src/cart.test.ts:4:3"},
			failure{"b", "TypeError: Cannot read properties of undefined (reading 'id')\n ❯ name src/user.ts:88:5\n ❯ src/user.test.ts:4:3"}, false},
		{"undefined in different files, in Mocha",
			failure{"a", "TypeError: Cannot read properties of undefined (reading 'id')\n    at total (src/cart.ts:12:5)\n    at Context.<anonymous> (test/cart.ts:4:3)"},
			failure{"b", "TypeError: Cannot read properties of undefined (reading 'id')\n    at name (src/user.ts:88:5)\n    at Context.<anonymous> (test/user.ts:4:3)"}, false},
		{"undefined in one function, below a library",
			failure{"a", "TypeError: Cannot read properties of undefined (reading 'id')\n    at run (/home/x/app/node_modules/lib/i.js:1:2)\n    at async total (file:///home/x/app/src/cart.ts:12:5)\n    at /home/x/app/test/a.ts:4:3"},
			failure{"b", "TypeError: Cannot read properties of undefined (reading 'id')\n    at async total (file:///home/x/app/src/cart.ts:19:5)\n    at /home/x/app/test/b.ts:4:3"}, true},
		{"None in different files, in pytest",
			failure{"test_a", "tests/test_a.py:4: \n_ _ _\n>       return x.id\nE       AttributeError: 'NoneType' object has no attribute 'id'\n\nsrc/cart.py:12: AttributeError"},
			failure{"test_b", "tests/test_b.py:4: \n_ _ _\n>       return y.id\nE       AttributeError: 'NoneType' object has no attribute 'id'\n\nsrc/user.py:88: AttributeError"}, false},
		{"None in one Python function",
			failure{"test_a", "Traceback (most recent call last):\n  File \"/w/tests/test_a.py\", line 3, in test_a\n  File \"/w/src/cart.py\", line 9, in total\nAttributeError: 'NoneType' object has no attribute 'id'"},
			failure{"test_b", "Traceback (most recent call last):\n  File \"/w/tests/test_b.py\", line 3, in test_b\n  File \"/w/src/cart.py\", line 9, in total\nAttributeError: 'NoneType' object has no attribute 'id'"}, true},
	} {
		a, b := ErrorID(c.a.message, c.a.name), ErrorID(c.b.message, c.b.name)
		if same := a == b && a != ""; same != c.same {
			t.Errorf("%s: same = %v (%q, %q), want %v", c.name, same, a, b, c.same)
		}
	}
}

func TestErrorIDOfMessagesThatDoNotTell(t *testing.T) {
	for _, m := range []string{
		"", "Failed", "exit status 1", "    a_test.go:3: got 3, want 4", "E       assert 3 == 4",
		"E       AssertionError: assert {'a': 1} == {'a': 2}", "TestLock failed", "AssertionError: Timed out retrying after 4000ms: expected false to be true",
		"    a_test.go:7: boom", "TypeError: Cannot read properties of undefined (reading 'id')", "E       AttributeError: 'NoneType' object has no attribute 'id'",
	} {
		if id := ErrorID(m, "TestLock"); id != "" {
			t.Errorf("%q has the id %q, want none", m, id)
		}
	}
}

func TestErrorTitle(t *testing.T) {
	for _, c := range []struct{ message, name, want string }{
		{"=== RUN   TestLock\n    lock_test.go:41: timed out waiting for lock\n--- FAIL: TestLock (1.50s)", "TestLock", "timed out waiting for lock"},
		{"def test_a():\n>       load(1)\nE       OSError: [Errno 28] No space left on device", "test_a", "OSError: [Errno 28] No space left on device"},
		{"    a_test.go:3: \n        \tError Trace:\t/src/a_test.go:3\n        \tError:      \tReceived unexpected error:\n        \t            \tdial tcp: refused", "TestA", "Error: Received unexpected error: dial tcp: refused"},
		{"  [chromium] › math.spec.js:4:3 › math › adds ─────\n\n    Test timeout of 30000ms exceeded.", "math › adds", "Test timeout of 30000ms exceeded."},
		{strings.Repeat("ä", 300), "x", strings.Repeat("ä", 197) + "..."},
		{"", "x", ""},
	} {
		if got := ErrorTitle(c.message, c.name); got != c.want {
			t.Errorf("ErrorTitle(%q) = %q, want %q", c.message, got, c.want)
		}
	}
}

func BenchmarkErrorID(b *testing.B) {
	m := "java.net.ConnectException: Connection refused" + strings.Repeat("\n\tat com.acme.service.Client.connect(Client.java:120)", 80)
	for b.Loop() {
		ErrorID(m, "loads")
	}
}

func BenchmarkFingerprint(b *testing.B) {
	m := "java.net.ConnectException: Connection refused" + strings.Repeat("\n\tat com.acme.service.Client.connect(Client.java:120)", 80)
	for b.Loop() {
		Fingerprint(m)
	}
}
