package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/source"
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
	opt := RunOptions{BaseURL: "https://ft.example/", HeadSHA: "feed", Checkout: source.Checkout{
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
	if r.Output.Title != "2 of 3 failures not muted" || strings.Contains(r.Output.Summary, "<!--") || !strings.Contains(r.Output.Summary, "pkg::TestBroken") {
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
		{"open", []store.RunTest{muted, open}, nil, "failure", "1 of 2 failures not muted"},
		{"muted by run", []store.RunTest{muted}, code(0), "success", "Every failure is quarantined (1)"},
		{"build error", nil, code(2), "failure", "Test command exited with status 2"},
		{"crash after a muted failure", []store.RunTest{muted}, code(1), "failure", "Test command exited with status 1"},
		{"step ignores failures", []store.RunTest{open}, code(0), "success", "1 of 1 failures not muted"},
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
	reqs := checkRequests(t, sum, RunOptions{Checkout: source.Checkout{Files: []string{"p/a_test.go"}}})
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
