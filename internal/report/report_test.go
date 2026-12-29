package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func rows() []store.TestStatus {
	return []store.TestStatus{{
		Suite: "api", Key: "pkg::TestX", Classname: "pkg", Name: "TestX", Variant: "linux",
		LastFailure: "timeout after 5s\nstack...", Cost: &store.Cost{BuildsBroken: 7, LostMS: 3_900_000, LostEstimated: true},
		Status: score.Status{State: score.Flaky, Score: 0.3125, Runs: 6, MixedCommits: 2},
	}}
}

func TestText(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, "text", rows()); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"STATE", "FLAKY  7       ~1h 5m  0.31", "pkg::TestX", "linux", "timeout after 5s"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "stack...") {
		t.Error("only the first failure line belongs in the table")
	}
}

func TestCostsNotKnown(t *testing.T) {
	rs := rows()
	rs[0].Cost = nil
	for format, want := range map[string]string{"text": "STATE  SCORE", "markdown": "| FLAKY | 0.31 |", "json": `"key": "pkg::TestX"`} {
		var b bytes.Buffer
		if err := Write(&b, format, rs); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) || strings.Contains(b.String(), "builds_broken") {
			t.Errorf("%s: %s", format, b.String())
		}
	}
}

func TestTextEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, "", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "No tests match") {
		t.Errorf("got %q", b.String())
	}
}

func TestJSON(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, "json", rows()); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Tests []map[string]any `json:"tests"`
	}
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Tests) != 1 || got.Tests[0]["state"] != "FLAKY" || got.Tests[0]["key"] != "pkg::TestX" || got.Tests[0]["mixed_commits"] != 2.0 {
		t.Errorf("got %+v", got)
	}
	b.Reset()
	_ = Write(&b, "json", nil)
	if !strings.Contains(b.String(), `"tests": []`) {
		t.Errorf("empty json = %s", b.String())
	}
}

func TestUnknownFormat(t *testing.T) {
	if err := Write(&bytes.Buffer{}, "xml", nil); err == nil {
		t.Fatal("want error")
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine(strings.Repeat("é", 100), 10); got != strings.Repeat("é", 7)+"..." {
		t.Errorf("got %q", got)
	}
}

func summary() store.RunSummary {
	return store.RunSummary{
		Run: store.RunInfo{ID: 7, Suite: "api", Variant: "linux", SHA: "0123456789abcdef", Total: 50, Failed: 3},
		Tests: []store.RunTest{
			{TestID: 1, Key: "pkg::TestMuted", Outcome: "failed", Attempts: 2, FailedAttempts: 2, State: score.Flaky, Quarantined: "mute", Message: "lock timeout"},
			{TestID: 2, Key: "pkg::TestBroken", Outcome: "failed", Attempts: 1, FailedAttempts: 1, State: score.Broken, Quarantined: "mute", BrokenAnywhere: true},
			{TestID: 3, Key: "pkg::Test|Pipe", Outcome: "failed", Attempts: 1, FailedAttempts: 1, Message: "<img src=x> @octocat\nmore"},
			{TestID: 4, Key: "pkg::TestRetry", Outcome: "passed", Attempts: 2, FailedAttempts: 1, State: score.New},
		},
	}
}

func TestRunMarkdown(t *testing.T) {
	var b bytes.Buffer
	if err := WriteRun(&b, "markdown", summary(), RunOptions{BaseURL: "https://ft.example/"}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"<!-- flaketrap suite=api variant=linux -->\n",
		"### flaketrap: <code>api</code> (<code>linux</code>)",
		"[Run 7](https://ft.example/runs/7): 50 tests, 3 failed at <code>01234567</code>.",
		"**2 of 3 failures are not muted by quarantine.**",
		"1 quarantined test is now BROKEN",
		"| failed | [<code>pkg::TestMuted</code>](https://ft.example/tests/1) |  | FLAKY, quarantined | 2/2 | <code>lock timeout</code> |",
		"BROKEN, quarantined but not muted",
		"<code>pkg::Test&#124;Pipe</code>",
		"<code>&lt;img src=x&gt; @octocat</code>",
		"| passed on retry |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "<img") || strings.Contains(out, "\nmore") {
		t.Errorf("unescaped or multi-line failure text:\n%s", out)
	}
}

func TestRunMarkdownAllMuted(t *testing.T) {
	sum := summary()
	sum.Tests = sum.Tests[:1]
	var b bytes.Buffer
	_ = WriteRun(&b, "markdown", sum, RunOptions{})
	if !strings.Contains(b.String(), "**The only failure is a quarantined test.**") || strings.Contains(b.String(), "](") {
		t.Errorf("got\n%s", b.String())
	}
	sum.Tests = nil
	b.Reset()
	_ = WriteRun(&b, "markdown", sum, RunOptions{})
	if !strings.Contains(b.String(), "No test failed.") {
		t.Errorf("got\n%s", b.String())
	}
}

func TestRunTextAndJSON(t *testing.T) {
	var b bytes.Buffer
	_ = WriteRun(&b, "text", summary(), RunOptions{})
	for _, want := range []string{"run 7 (api, linux): 50 tests, 3 failed, 1 quarantined, 1 passed on retry", "FAILED  pkg::TestMuted [FLAKY, quarantined]", "RETRIED pkg::TestRetry"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
	b.Reset()
	_ = WriteRun(&b, "json", store.RunSummary{}, RunOptions{})
	if !strings.Contains(b.String(), `"tests": []`) {
		t.Errorf("json = %s", b.String())
	}
	if err := WriteRun(&b, "xml", summary(), RunOptions{}); err == nil {
		t.Error("unknown format accepted")
	}
}

func TestStatusMarkdown(t *testing.T) {
	var b bytes.Buffer
	_ = Write(&b, "markdown", rows())
	if !strings.Contains(b.String(), "| FLAKY | 7 | ~1h 5m | 0.31 | 6 | 0 | 2 | 0 | <code>api</code> | <code>linux</code> | <code>pkg::TestX</code> |") {
		t.Errorf("got\n%s", b.String())
	}
}

func TestMarkerCannotCloseComment(t *testing.T) {
	m := Marker("----><img src=x>", "a b")
	if strings.Count(m, "-->") != 1 || !strings.HasSuffix(m, " -->") || strings.Contains(m, "<img") {
		t.Fatalf("marker = %q", m)
	}
}

func TestCodeIsNotMarkdown(t *testing.T) {
	got := code("[a](http://x.example) ![i](x) `c` *b* _u_ ~~s~~ $m$ www.x.example a|b \\ <b>&\"'")
	for _, raw := range []string{"[", "]", "`", "*", "_", "~", "$", "://", "www.", "|", `\`, "<b>", `"`, "'"} {
		if strings.Contains(strings.TrimSuffix(strings.TrimPrefix(got, "<code>"), "</code>"), raw) {
			t.Errorf("%q is not encoded in %s", raw, got)
		}
	}
}

func TestRunShowsOwners(t *testing.T) {
	sum := summary()
	sum.Tests[2].Owner = "@acme/a_b @me"
	for format, want := range map[string][]string{
		"markdown": {
			"| Result | Test | Owner | Variant | State | Failed attempts | Failure |\n|---|---|---|---|---|--:|---|\n",
			"</code> | <code>@acme/a&#95;b @me</code> |  | not scored |",
			"<code>pkg::TestMuted</code> |  |  | FLAKY",
		},
		"text": {"pkg::Test|Pipe [not scored] 1/1 attempts failed, owner @acme/a_b @me: <img"},
	} {
		var b bytes.Buffer
		if err := WriteRun(&b, format, sum, RunOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%s: missing %q in\n%s", format, w, b.String())
			}
		}
	}
}
