package quarantine

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func entry(class, name, file string) store.QuarantineEntry {
	return store.QuarantineEntry{Suite: "api", Classname: class, Name: name, File: file, Mode: store.ModeMute,
		Key: class + "::" + name, State: score.Flaky}
}

func export(t *testing.T, format string, es ...store.QuarantineEntry) string {
	t.Helper()
	var b bytes.Buffer
	if err := Export(&b, format, es); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestExportFormats(t *testing.T) {
	broken := entry("sample.BasicsTest", "alwaysFails()", "")
	broken.State = score.Broken
	tests := []struct {
		format string
		in     []store.QuarantineEntry
		want   string
	}{
		{"go-skip", []store.QuarantineEntry{
			entry("example.com/calc", "TestDiv", ""),
			entry("example.com/calc", "TestAdd", ""),
			entry("example.com/calc", "TestAdd/zero", ""),
			entry("example.com/store", "TestLock/slow_path", ""),
			entry("example.com/store", "TestLock/fast.path", ""),
			entry("example.com/store", "TestOther/x", ""),
		}, "go test -skip '^(TestAdd|TestDiv)$' example.com/calc\n" +
			"go test -skip '^TestLock$/^(fast\\.path|slow_path)$' example.com/store\n" +
			"# cannot also skip example.com/store TestOther/x; keep it in mute mode\n"},
		{"pytest", []store.QuarantineEntry{
			entry("tests.test_sample", "test_param[caf\\xe9]", ""),
			entry("tests.test_sample.TestGroup", "test_y", "tests/test_sample.py"),
			entry("pkg.mod.TestA.TestNested", "test_z", ""),
		}, "--deselect 'pkg/mod.py::TestA::TestNested::test_z'\n" +
			"--deselect 'tests/test_sample.py::TestGroup::test_y'\n" +
			"--deselect 'tests/test_sample.py::test_param[caf\\xe9]'\n"},
		{"jest", []store.QuarantineEntry{entry("", "math adds (two) numbers", "tests/m.test.js"), entry("", "it's odd", "x.js")},
			"-t '^(?!(?:it'\\''s odd|math adds \\(two\\) numbers)$)'\n"},
		{"vitest", []store.QuarantineEntry{entry("tests/math.test.js", "math > adds two numbers", "")},
			"-t '^(?!math(?: > | )adds two numbers$)'\n"},
		{"jest", []store.QuarantineEntry{entry("", "parses a > b", "f.js")},
			"-t '^(?!parses a > b$)'\n"},
		{"playwright", []store.QuarantineEntry{entry("math.spec.js", "math › adds two numbers", "")},
			`--grep-invert '(?:^| )math\.spec\.js math adds two numbers(?: @\S+)*$'` + "\n"},
		{"surefire", []store.QuarantineEntry{entry("sample.BasicsTest", "sums(int, int, int)[1]", ""),
			entry("sample.BasicsTest", "sums(int, int, int)[2]", ""), entry("sample.BasicsTest$WhenEmpty", "isEmpty", ""), broken},
			"# mvn test -Dsurefire.excludesFile=.flaketrap/surefire-excludes.txt (Surefire 3.0.0-M6 or later)\n" +
				"sample.BasicsTest#sums\nsample.BasicsTest$WhenEmpty#isEmpty\n"},
		{"gradle", []store.QuarantineEntry{entry("sample.RetryTest", "flaky()", ""), entry("sample.BasicsTest$WhenEmpty", "isEmpty()", "")},
			"tasks.test {\n    filter {\n        excludeTestsMatching(\"sample.BasicsTest\\$WhenEmpty.isEmpty\")\n" +
				"        excludeTestsMatching(\"sample.RetryTest.flaky\")\n    }\n}\n"},
		{"dotnet", []store.QuarantineEntry{
			entry("Sample.Tests.CalculatorTests", "CalculatorTests.Adds", ""),
			entry("Sample.Tests.CalculatorTests", "Sample.Tests.CalculatorTests.Subtracts", ""),
			entry("Sample.Tests.CalculatorTests", "Sums(a: 1, b: 2, expected: 3)", ""),
			entry("Sample.Tests.CalculatorTests+WhenEmpty", "WhenEmpty.IsZero", ""),
			entry("Sample.Tests.CalculatorTests+WhenEmpty", "CalculatorTests+WhenEmpty.IsEmpty", ""),
			entry("Tests", "``odd, name=1``", ""),
		}, "--filter 'FullyQualifiedName!=Sample.Tests.CalculatorTests+WhenEmpty.IsEmpty&FullyQualifiedName!=Sample.Tests.CalculatorTests+WhenEmpty.IsZero&" +
			"FullyQualifiedName!=Sample.Tests.CalculatorTests.Adds&FullyQualifiedName!=Sample.Tests.CalculatorTests.Subtracts&" +
			"FullyQualifiedName!=Sample.Tests.CalculatorTests.Sums&FullyQualifiedName!=Tests.``odd\\, name\\=1``'\n"},
		{"rspec", []store.QuarantineEntry{entry("spec.calculator_spec", `Calculator "quotes" #{x}`, "spec/calculator_spec.rb")},
			"QUARANTINED = [\n  \"Calculator \\\"quotes\\\" \\#{x}\",\n].freeze\n\nRSpec.configure do |config|\n" +
				"  config.filter_run_excluding full_description: ->(d) { QUARANTINED.include?(d) }\nend\n"},
	}
	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			if got := export(t, tt.format, tt.in...); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
	if err := Export(&bytes.Buffer{}, "nunit", nil); err == nil {
		t.Fatal("unknown format accepted")
	}
	if got := export(t, "jest"); got != "" {
		t.Fatalf("empty jest export = %q", got)
	}
}

// The jest pattern must skip exactly the quarantined names, so check it
// against a regexp engine with the same lookahead semantics as JavaScript
// for the simple cases: Go has no lookahead, so test the inner alternation.
func TestJSPatternMatchesOnlyQuarantined(t *testing.T) {
	out := export(t, "jest", entry("", "a b", "f"), entry("", "a.c", "f"))
	inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(out), "-t '^(?!"), "$)'")
	re := regexp.MustCompile("^" + inner + "$")
	for name, want := range map[string]bool{"a b": true, "a.c": true, "abc": false, "a b c": false} {
		if re.MatchString(name) != want {
			t.Errorf("%q matched = %v", name, !want)
		}
	}
}

func TestFileRoundTrip(t *testing.T) {
	broken := entry("c", "b", "")
	broken.State = score.Broken
	other := entry("c", "o", "")
	other.Suite = "web"
	exp := entry("c", "a", "a_test.go")
	exp.ExpiresAt = time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	exp.Reason, exp.Owner = "4 mixed commits", "@db"
	exp.Mode, exp.KnownFailures = store.ModeMuteKnown, []string{"1234567890123456", "12e4567890123456", "9683d81d20c784b8"}
	f := FromEntries("api", []store.QuarantineEntry{exp, broken, other})
	if len(f.Tests) != 1 {
		t.Fatalf("tests = %+v, want BROKEN and other suites left out", f.Tests)
	}
	var b bytes.Buffer
	if err := Write(&b, f); err != nil {
		t.Fatal(err)
	}
	want := "version: 1\nsuite: api\ntests:\n  - key: c::a\n    file: a_test.go\n    mode: mute-known\n    reason: 4 mixed commits\n    owner: '@db'\n    expires: \"2026-12-28\"\n    known: [\"1234567890123456\", 12e4567890123456, 9683d81d20c784b8]\n"
	if b.String() != want {
		t.Fatalf("yaml =\n%s\nwant\n%s", b.String(), want)
	}
	got, err := Read(&b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Suite != "api" || len(got.Tests) != 1 || !reflect.DeepEqual(got.Tests[0], f.Tests[0]) {
		t.Fatalf("round trip = %+v", got)
	}
	e := got.Tests[0]
	if !e.Active(time.Date(2026, 12, 28, 23, 59, 0, 0, time.UTC)) || e.Active(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("expiry should end after the expiry date")
	}
}

func TestReadRejectsBadFiles(t *testing.T) {
	for name, body := range map[string]string{
		"version":  "version: 2\ntests: []\n",
		"no key":   "version: 1\ntests:\n  - mode: mute\n",
		"typo":     "version: 1\ntests:\n  - key: a\n    expiers: 2026-01-01\n",
		"bad date": "version: 1\ntests:\n  - key: a\n    expires: tomorrow\n",
		"empty":    "",
	} {
		if _, err := Read(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExportEscapes(t *testing.T) {
	if got := export(t, "rspec", entry("spec.x", "cost #$5 and #@a", "")); !strings.Contains(got, `"cost \#$5 and \#@a",`) {
		t.Errorf("rspec = %s", got)
	}
	if got := export(t, "dotnet", entry("Tests", "handles (café) input", "")); !strings.Contains(got, `FullyQualifiedName!=Tests.handles \(café\) input'`) {
		t.Errorf("dotnet = %s", got)
	}
	if got := export(t, "go-skip", entry("example.com/x;echo pwned", "TestA", "")); got != "go test -skip '^TestA$' 'example.com/x;echo pwned'\n" {
		t.Errorf("go-skip = %q", got)
	}
}

func TestJavaDisplayNamesAreNotExported(t *testing.T) {
	es := []store.QuarantineEntry{entry("sample.BasicsTest", "[1] 1, 2, 3", ""), entry("sample.BasicsTest", "handles café input", ""), entry("sample.RetryTest", "flaky()", "")}
	got := export(t, "gradle", es...)
	want := "// cannot skip sample.BasicsTest [1] 1, 2, 3: reported by display name; keep it in mute mode\n" +
		"// cannot skip sample.BasicsTest handles café input: reported by display name; keep it in mute mode\n" +
		"tasks.test {\n    filter {\n        excludeTestsMatching(\"sample.RetryTest.flaky\")\n    }\n}\n"
	if got != want {
		t.Errorf("gradle =\n%s\nwant\n%s", got, want)
	}
	if got := export(t, "surefire", es...); !strings.Contains(got, "sample.RetryTest#flaky\n") || strings.Contains(got, "sample.BasicsTest#\n") {
		t.Errorf("surefire =\n%s", got)
	}
}
