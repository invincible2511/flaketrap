package junit

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestFingerprintSameError(t *testing.T) {
	for name, msgs := range map[string][]string{
		"durations": {"timed out after 950ms", "timed out after 1.2s", "timed out after 1m3.5s"},
		"ids and addresses": {
			"no job 6f1c2a9e-1111-4222-8333-abcdefabcdef at 0x7ffee4", "no job 0a1b2c3d-9999-4aaa-8bbb-123456123456 at 0xc000123",
		},
		"clock": {"2026-12-29T10:00:01.123Z connection refused", "2026-12-30T23:59:59.001Z connection refused"},
		"workspace": {
			"open /home/runner/work/api/api/testdata/a.json: no such file", "open D:\\a\\api\\api\\testdata\\a.json: no such file",
		},
		"temporary directory": {"open /tmp/TestSave1234567/001/state.db: locked", "open /var/folders/x9/T/TestSave99/002/state.db: locked"},
		"java stack": {
			"refused\njava.net.ConnectException: refused\n\tat a.B.c(B.java:10)\n\tat java.base/java.lang.Thread.run(Thread.java:1583)\n\t... 12 more",
			"refused\njava.net.ConnectException: refused\n\tat java.base/sun.nio.ch.Net.connect(Net.java:1)\n\tat a.B.c(B.java:99)\n\tat a.Pool$1.run(Pool.java:3)",
		},
		"go logs": {
			"Failed\n2026/12/29 10:00:00 starting worker 3\n    store_test.go:41: timed out waiting for lock\n",
			"Failed\n2026/12/30 11:11:11 worker 7 slow\nretrying\n    store_test.go:57: timed out waiting for lock\n",
		},
		"go panic": {
			"panic: runtime error: index out of range [3] with length 3\n\ngoroutine 18 [running]:\nexample.com/a.F(0xc0001)\n\t/src/a.go:12 +0x1d",
			"panic: runtime error: index out of range [5] with length 5\n\ngoroutine 7 [running]:\nexample.com/a.F({0x1, 0x2})\n\t/src/b.go:99 +0x3f",
		},
		"pytest source": {
			"AssertionError: no row\nself = <t.T object at 0x7f01>\n    def test_a(self):\n>       check()\nE       AssertionError: no row\n\nt.py:14: AssertionError",
			"AssertionError: no row\nself = <t.T object at 0x7f99>\n    def test_a(self):\n        wait()\n>       check()\nE       AssertionError: no row\n\nt.py:15: AssertionError",
		},
		"javascript excerpt": {
			"Error: gone\n  10 | await a()\n> 11 | await b()\n     | ^\n    at /w/a.spec.ts:11:3", "Error: gone\n  20 | await z()\n> 21 | await b()\n     | ^\n    at /x/a.spec.ts:21:3",
		},
		"colours":        {"\x1b[31mexpected true\x1b[39m", "expected true", " [31mexpected true [39m"},
		"commits":        {"checkout of 1a2b3c4 failed", "checkout of fe09d8c failed"},
		"bracketed time": {"waited [30s]", "waited [1m30s]"},
		"dates":          {"expired Mon, 02 Jan 2026 10:00:00", "expired Tue, 13 Oct 2026 11:12:13"},
		"go-cmp spaces":  {"mismatch:\n- a: \"x\"", "mismatch:\n-\u00a0a:\u00a0\"x\""},
		"separators":     {`open testdata\a.json: gone`, "open testdata/a.json: gone"},
		"playwright polling": {
			"Error: timeout\nCall log:\n  - waiting for locator('#a')\n  - 2 × waiting for element", "Error: timeout\nCall log:\n  - waiting for locator('#a')\n  - not stable\n  - 9 × retry",
		},
		"data race": {
			"WARNING: DATA RACE\nWrite at 0x00c1 by goroutine 8:\n  a.Set()\n      /s/a.go:3 +0x1\n\nPrevious read at 0x00c1 by goroutine 7:\n  a.Get()\n      /s/a.go:9 +0x1",
			"WARNING: DATA RACE\nRead at 0x00c9 by goroutine 3:\n  a.Get()\n      /s/a.go:9 +0x1\n\nPrevious write at 0x00c9 by goroutine 4:\n  a.Set()\n      /s/a.go:3 +0x1",
		},
		"tokens": {"401 for ghp_" + strings.Repeat("a", 36), "401 for ghp_" + strings.Repeat("Z", 36)},
	} {
		for _, m := range msgs[1:] {
			if Fingerprint(m) != Fingerprint(msgs[0]) {
				t.Errorf("%s: different fingerprints\n%q\n%q", name, signature(msgs[0]), signature(m))
			}
		}
	}
}

func TestFingerprintDifferentError(t *testing.T) {
	msgs := []string{
		"",
		"timed out waiting for lock",
		"connection refused",
		"java.net.ConnectException: refused\n\tat a.B.c(B.java:10)",
		"java.lang.NullPointerException: Cannot invoke \"Object.toString()\" because \"value\" is null\n\tat a.B.c(B.java:10)",
		"Failed\n    store_test.go:41: timed out waiting for the lock",
		"Failed\n    store_test.go:41: Get() = \"\", want \"x\"",
		"Failed\n    store_test.go:41: \n        \tError:      \tNot equal: \n        \t            \texpected: \"a\"",
		"Failed\n    store_test.go:41: \n        \tError:      \tNot equal: \n        \t            \texpected: \"b\"",
		"E       AssertionError: no row",
		"E       KeyError: 'id'",
		"at least one of: a, b",
		"at least one of: c, d",
		"Failed\n    a_test.go:9: s.Get()",
		"Failed\n    a_test.go:9: s.Put()",
		"panic: assignment to entry in nil map\n\ngoroutine 18 [running]:",
		"    s_test.go:9: starting server\n    harness.go:55: connection refused",
		"    s_test.go:9: starting server\n    harness.go:55: balance got A want B",
		"WARNING: DATA RACE\nWrite at 0x00c1 by goroutine 8:\n  a.Set()\n\nPrevious read at 0x00c1 by goroutine 7:\n  a.Get()",
		"WARNING: DATA RACE\nWrite at 0x00c1 by goroutine 8:\n  a.Put()\n\nPrevious read at 0x00c1 by goroutine 7:\n  a.Get()",
		"panic: runtime error: invalid memory address\n\ngoroutine 18 [running]:\ntesting.tRunner.func1()\nexample.com/a.F(0x0)",
		"panic: runtime error: invalid memory address\n\ngoroutine 18 [running]:\ntesting.tRunner.func1()\nexample.com/a.G(0x0)",
		"java.lang.AssertionError\n\tat org.junit.Assert.fail(Assert.java:87)\n\tat a.B.one(B.java:10)",
		"java.lang.AssertionError\n\tat org.junit.Assert.fail(Assert.java:87)\n\tat a.B.two(B.java:10)",
		"Expected: true\nReceived: false\n> 11 | expect(paid).toBe(true)\n     | ^",
		"Expected: true\nReceived: false\n> 19 | expect(sent).toBe(true)\n     | ^",
		"GET /api/users/list failed",
		"GET /api/orders/list failed",
		"base64Encode is not defined",
		"utf8Decode is not defined",
		"ORA-00060: x",
		"ORA-00942: x",
		"unexpected status 503",
		"unexpected status 500",
		"expected true to be false\n    at /w/a.spec.ts:11:3",
		"expected 'Paris' to equal 'Rome'\n    at /w/a.spec.ts:11:3",
	}
	seen := map[string]string{}
	for _, m := range msgs {
		fp := Fingerprint(m)
		if other, ok := seen[fp]; ok {
			t.Errorf("%q and %q have one fingerprint", other, m)
		}
		seen[fp] = m
	}
}

// Configured redaction may differ between the machine that runs the tests and
// the server, and their fingerprints are compared.
func TestFingerprintIgnoresConfiguredRedaction(t *testing.T) {
	red, err := NewRedactor([]string{"customer"})
	if err != nil {
		t.Fatal(err)
	}
	const doc = `<testsuite><testcase classname="c" name="n"><failure>no customer</failure></testcase></testsuite>`
	plain, err := Parse(strings.NewReader(doc), Options{})
	if err != nil {
		t.Fatal(err)
	}
	clean, err := Parse(strings.NewReader(doc), Options{Redactor: red})
	if err != nil {
		t.Fatal(err)
	}
	if plain[0].Message == clean[0].Message || plain[0].FailureFP != clean[0].FailureFP {
		t.Errorf("plain = %+v\nclean = %+v", plain[0], clean[0])
	}
}

// A real bug can show up in a later attempt only.
func TestFingerprintOfEveryAttempt(t *testing.T) {
	fps := func(doc string) string {
		t.Helper()
		got, err := Parse(strings.NewReader(doc), Options{})
		if err != nil || len(got) != 1 {
			t.Fatalf("%+v, %v", got, err)
		}
		return got[0].FailureFP
	}
	refused, total := Fingerprint("connection refused"), Fingerprint("wrong total")
	want := joinFingerprints([]string{total, refused, total})
	for name, doc := range map[string]string{
		"surefire":       `<testsuite><testcase classname="c" name="n"><failure>connection refused</failure><rerunFailure>wrong total</rerunFailure></testcase></testsuite>`,
		"repeated cases": `<testsuite><testcase classname="c" name="n"><failure>wrong total</failure></testcase><testcase classname="c" name="n"><failure message="connection refused"/></testcase></testsuite>`,
	} {
		if got := fps(doc); got != want || len(Fingerprints(got)) != 2 {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := fps(`<testsuite><testcase classname="c" name="n"><failure/></testcase></testsuite>`); got != Fingerprint("") {
		t.Errorf("failure without a message: %q", got)
	}
	if got := fps(`<testsuite><testcase classname="c" name="n"/></testsuite>`); got != "" {
		t.Errorf("passed: %q", got)
	}
}

func TestErrorAfterALongLogCounts(t *testing.T) {
	log := strings.Repeat("    a_test.go:5: still waiting\n", 5000)
	if Fingerprint(bounded(log+"    a_test.go:9: got A\n")) == Fingerprint(bounded(log+"    a_test.go:9: got B\n")) {
		t.Error("the error at the end of a long log does not count")
	}
}

func bounded(s string) string {
	var b boundedText
	for len(s) > 0 {
		n := min(len(s), 1000)
		b.write(s[:n])
		s = s[n:]
	}
	return b.string()
}

// Lines and texts are only searched when they contain what every match has.
func TestShortcutsMissNothing(t *testing.T) {
	parts := []string{"at ", "at a.B.c(", "async ", "new ", "(B.java:3)", ")", ":4:5", "... ", "12 ", "more", "common frames", "File \"", "a.py", "\", line 3",
		":3: ", "Err", "a.rb", ":3:in `", "❯ ", "x:3", "3 |", "|", "^", "goroutine ", "7 [", "created by ", "f ", "in goroutine", "a.go", ":3", " +0x1f", "pkg.F", "(0x1)", "(...)", " "}
	rng := rand.New(rand.NewPCG(1, 2))
	matches := make([]int, len(frameREs))
	for range 300_000 {
		line := ""
		for range 1 + rng.IntN(5) {
			line += parts[rng.IntN(len(parts))]
		}
		for i, f := range frameREs {
			if f.re.MatchString(line) {
				matches[i]++
				if !strings.Contains(line, f.has) {
					t.Fatalf("%s matches %q, which has no %q", f.re, line, f.has)
				}
			}
		}
	}
	for i, n := range matches {
		if n == 0 {
			t.Errorf("no line matches %s", frameREs[i].re)
		}
	}
	id := strings.Repeat("a1B2", 10)
	for i, secret := range []string{"ghp_" + id, "ghr_" + id, "ft_" + strings.Repeat("0a", 32), "fts_" + strings.Repeat("0a", 32), "github_pat_" + id,
		"AKIA" + strings.Repeat("A1", 8), "ASIA" + strings.Repeat("A1", 8), "AWS_Secret_access_key = x", "aws_\u017fecret_access_\u212aey=x", "eyJa.eyJb.c", "Bearer x"} {
		if !builtinSecrets.MatchString(secret) || !mayHaveSecret(secret) {
			t.Errorf("secret %d is not found", i)
		}
	}
}
