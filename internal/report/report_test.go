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
		LastFailure: "timeout after 5s\nstack...",
		Status:      score.Status{State: score.Flaky, Score: 0.3125, Runs: 6, MixedCommits: 2},
	}}
}

func TestText(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, "text", rows()); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"STATE", "FLAKY", "0.31", "pkg::TestX", "linux", "timeout after 5s"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "stack...") {
		t.Error("only the first failure line belongs in the table")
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
