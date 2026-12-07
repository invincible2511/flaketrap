package junit

import (
	"bytes"
	"compress/gzip"
	"errors"
	"strings"
	"testing"
)

func parseString(t *testing.T, s string, opt Options) []Result {
	t.Helper()
	rs, err := Parse(strings.NewReader(s), opt)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return rs
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		in   string
		lim  Limits
		want error
	}{
		{"empty", "", Limits{}, ErrEmptyInput},
		{"only prolog", `<?xml version="1.0"?>`, Limits{}, ErrEmptyInput},
		{"not junit", `<html><body/></html>`, Limits{}, ErrNotJUnit},
		{"too deep", `<testsuites><testsuite><a><b><c/></b></a></testsuite></testsuites>`, Limits{MaxBytes: 1 << 20, MaxCases: 10, MaxDepth: 3}, ErrTooDeep},
		{"too many cases", `<testsuite><testcase name="a"/><testcase name="b"/></testsuite>`, Limits{MaxBytes: 1 << 20, MaxCases: 1, MaxDepth: 10}, ErrTooMany},
		{"too large", `<testsuite><testcase name="` + strings.Repeat("a", 200) + `"/></testsuite>`, Limits{MaxBytes: 64, MaxCases: 10, MaxDepth: 10}, ErrTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tt.in), Options{Limits: tt.lim})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestParseMalformed(t *testing.T) {
	for _, in := range []string{
		`<testsuite><testcase name="a">`,
		`<testsuite><testcase name="a"></testsuite>`,
		`<testsuite name="&bogus;"/>`,
		`<?xml version="1.0" encoding="shift_jis"?><testsuite/>`,
		"\x1f\x8bnot gzip",
	} {
		if _, err := Parse(strings.NewReader(in), Options{}); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", in)
		}
	}
}

func TestParseOutcomesAndAttempts(t *testing.T) {
	in := `<testsuites>
<testsuite name="s">
  <testcase classname="c" name="pass" time="1.5"/>
  <testcase classname="c" name="fail"><failure message="boom">trace</failure></testcase>
  <testcase classname="c" name="error"><error message="npe"/></testcase>
  <testcase classname="c" name="skip"><skipped message="later"/></testcase>
  <testcase classname="c" name="flaky"><flakyFailure message="f1"/><flakyError message="f2"/></testcase>
  <testcase classname="c" name="rerun"><failure message="r"/><rerunFailure/><rerunError/></testcase>
  <testcase classname="c" name="repeat"><failure message="first"/></testcase>
  <testcase classname="c" name="repeat"/>
  <testcase classname="" name="nocls"/>
  <testcase classname="c" name="late"><skipped/></testcase>
  <testcase classname="c" name="late"/>
</testsuite>
</testsuites>`
	got := parseString(t, in, Options{})
	want := map[string]struct {
		out              Outcome
		attempts, failed int
	}{
		"c::pass":   {Passed, 1, 0},
		"c::fail":   {Failed, 1, 1},
		"c::error":  {Failed, 1, 1},
		"c::skip":   {Skipped, 0, 0},
		"c::flaky":  {Passed, 3, 2},
		"c::rerun":  {Failed, 3, 3},
		"c::repeat": {Passed, 2, 1},
		"s::nocls":  {Passed, 1, 0},
		"c::late":   {Passed, 1, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(got), len(want), got)
	}
	for _, r := range got {
		w, ok := want[r.Key]
		if !ok {
			t.Errorf("unexpected key %q", r.Key)
			continue
		}
		if r.Outcome != w.out || r.Attempts != w.attempts || r.FailedAttempts != w.failed {
			t.Errorf("%s: got %s %d/%d, want %s %d/%d", r.Key, r.Outcome, r.FailedAttempts, r.Attempts, w.out, w.failed, w.attempts)
		}
	}
	if got[0].DurationMS != 1500 {
		t.Errorf("duration = %d, want 1500", got[0].DurationMS)
	}
	if got[1].Message != "boom\ntrace" || got[1].FailureFP == "" {
		t.Errorf("message = %q fp = %q", got[1].Message, got[1].FailureFP)
	}
}

func TestParseNeverKeepsSystemOut(t *testing.T) {
	in := `<testsuite><testcase classname="c" name="t">
<failure message="m">trace</failure>
<system-out>SECRET-OUT</system-out><system-err>SECRET-ERR</system-err>
</testcase>
<testcase classname="c" name="f"><flakyFailure message="x"><stackTrace>st</stackTrace><system-out>SECRET-FLAKY<b>SECRET-NESTED</b></system-out></flakyFailure></testcase>
<system-out>SECRET-SUITE</system-out></testsuite>`
	for _, r := range parseString(t, in, Options{}) {
		if strings.Contains(r.Message, "SECRET") {
			t.Errorf("%s kept output: %q", r.Key, r.Message)
		}
	}
}

func TestRedactionAndTruncation(t *testing.T) {
	red, err := NewRedactor([]string{`internal-[0-9]+`})
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{
		"ghp_" + strings.Repeat("a", 36),
		"github_pat_" + strings.Repeat("B", 30),
		"AKIAABCDEFGHIJKLMNOP",
		"aws_secret_access_key=abc/def",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl",
		"Authorization: Bearer abc.def-ghi",
		"internal-12345",
	}
	msg := strings.Join(secrets, " ")
	in := `<testsuite><testcase classname="c" name="t"><failure message="` + msg + `">` + strings.Repeat("é", 5000) + `</failure></testcase></testsuite>`
	r := parseString(t, in, Options{Redactor: red})[0]
	for _, s := range secrets {
		if strings.Contains(r.Message, s) {
			t.Errorf("secret %q survived", s)
		}
	}
	if len(r.Message) > MaxMessageBytes {
		t.Errorf("message is %d bytes, cap is %d", len(r.Message), MaxMessageBytes)
	}
	if !strings.Contains(r.Message, redacted) {
		t.Error("no redaction marker")
	}
	if !strings.HasSuffix(r.Message, "é") {
		t.Error("truncation split a rune")
	}
}

func TestNewRedactorRejectsBadPattern(t *testing.T) {
	if _, err := NewRedactor([]string{"["}); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseGzipBOMAndLatin1(t *testing.T) {
	doc := `<testsuite><testcase classname="c" name="t"/></testsuite>`
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(doc))
	_ = zw.Close()
	if r := parseString(t, buf.String(), Options{}); len(r) != 1 {
		t.Fatalf("gzip: got %d results", len(r))
	}
	if r := parseString(t, "\xef\xbb\xbf"+doc, Options{}); len(r) != 1 {
		t.Fatalf("bom: got %d results", len(r))
	}
	latin := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><testsuite><testcase classname=\"c\" name=\"caf\xe9\"/></testsuite>"
	if r := parseString(t, latin, Options{}); r[0].Name != "café" {
		t.Fatalf("latin1: name = %q", r[0].Name)
	}
}

func TestPlaywrightHostnameIsVariant(t *testing.T) {
	in := `<testsuites id="" name="">
<testsuite name="a.spec.ts" hostname="chromium"><testcase classname="a.spec.ts" name="t"/></testsuite>
<testsuite name="a.spec.ts" hostname="firefox"><testcase classname="a.spec.ts" name="t"><failure message="x"/></testcase></testsuite>
</testsuites>`
	rs := parseString(t, in, Options{})
	if len(rs) != 2 || rs[0].Variant != "chromium" || rs[1].Variant != "firefox" || rs[1].Outcome != Failed {
		t.Fatalf("got %+v", rs)
	}
	other := `<testsuites><testsuite hostname="build-42"><testcase classname="c" name="t"/></testsuite></testsuites>`
	if rs := parseString(t, other, Options{}); rs[0].Variant != "" {
		t.Fatalf("machine hostname became a variant: %+v", rs)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`<testsuites><testsuite name="s"><testcase classname="c" name="t"><failure message="m">x</failure></testcase></testsuite></testsuites>`)
	f.Add(`<testsuite><testcase name="a"><flakyFailure/><rerunFailure/><skipped/></testcase></testsuite>`)
	f.Add(`<testsuite><testcase>`)
	f.Fuzz(func(t *testing.T, s string) {
		rs, err := Parse(strings.NewReader(s), Options{Limits: Limits{MaxBytes: 1 << 16, MaxCases: 100, MaxDepth: 16}})
		if err != nil {
			return
		}
		for _, r := range rs {
			if r.FailedAttempts > r.Attempts || r.FailedAttempts < 0 {
				t.Fatalf("bad attempts %+v", r)
			}
			if len(r.Message) > MaxMessageBytes {
				t.Fatalf("message too long")
			}
		}
	})
}
