package report

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/invincible2511/flaketrap/internal/source"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	// maxPerRequest is GitHub's limit on annotations in one request; an
	// update appends its annotations to those already there.
	maxPerRequest = 50
	// maxAnnotations keeps a build that breaks every test from flooding the
	// pull request. The summary table still lists them.
	maxAnnotations = 100
	maxTitleRunes  = 255
)

type checkRequest struct {
	Name       string      `json:"name"`
	HeadSHA    string      `json:"head_sha,omitempty"`
	ExternalID string      `json:"external_id,omitempty"`
	DetailsURL string      `json:"details_url,omitempty"`
	Status     string      `json:"status"`
	Conclusion string      `json:"conclusion"`
	Output     checkOutput `json:"output"`
}

type checkOutput struct {
	Title       string       `json:"title"`
	Summary     string       `json:"summary"`
	Annotations []annotation `json:"annotations,omitempty"`
}

type annotation struct {
	Path       string `json:"path"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Level      string `json:"annotation_level"`
	Title      string `json:"title"`
	Message    string `json:"message"`
	RawDetails string `json:"raw_details,omitempty"`
}

// writeCheck writes the bodies of GitHub check run requests, one per line:
// the first creates the check run, the others update it with more
// annotations.
func writeCheck(w io.Writer, sum store.RunSummary, opt RunOptions) error {
	r := sum.Run
	sha := cmp.Or(opt.HeadSHA, r.SHA)
	if sha == "" {
		return errors.New("report: a check run needs a commit SHA")
	}
	var md strings.Builder
	if err := writeRunMarkdown(&md, sum, opt); err != nil {
		return err
	}
	_, summary, _ := strings.Cut(md.String(), "\n") // the marker line
	title, note, ok := checkVerdict(sum, opt.ExitCode)
	if note != "" {
		summary = note + "\n\n" + summary
	}
	anns, more := annotations(sum.Tests, opt.Checkout)
	if more > 0 {
		summary += fmt.Sprintf("\nThe first %d tests are annotated; %d more are not.\n", len(anns), more)
	}
	req := checkRequest{
		Name: "flaketrap: " + r.Suite, HeadSHA: sha, ExternalID: strconv.FormatInt(r.ID, 10),
		Status: "completed", Conclusion: "failure",
		Output: checkOutput{Title: title, Summary: summary},
	}
	if r.Variant != "" {
		req.Name += " (" + r.Variant + ")"
	}
	if ok {
		req.Conclusion = "success"
	}
	if base := strings.TrimRight(opt.BaseURL, "/"); base != "" {
		req.DetailsURL = fmt.Sprintf("%s/runs/%d", base, r.ID)
	}
	enc := json.NewEncoder(w)
	for first := true; first || len(anns) > 0; first = false {
		n := min(len(anns), maxPerRequest)
		req.Output.Annotations, anns = anns[:n], anns[n:]
		if err := enc.Encode(req); err != nil {
			return fmt.Errorf("report: encode check run: %w", err)
		}
		req.HeadSHA = ""
	}
	return nil
}

// checkVerdict decides the check run. With an exit status it agrees with
// the CI step that ran the tests; without one, any failure that is not
// muted fails it.
func checkVerdict(sum store.RunSummary, exit *int) (title, note string, ok bool) {
	c := countRun(sum)
	open := c.failed - c.muted
	switch {
	case open > 0:
		title = fmt.Sprintf("%d of %d failures not muted", open, c.failed)
	case c.muted > 0:
		title = fmt.Sprintf("Every failure is quarantined (%d)", c.muted)
	case c.retried > 0:
		title = fmt.Sprintf("No test failed, %d passed on retry", c.retried)
	default:
		title = "No test failed"
	}
	if exit == nil {
		return title, "", open == 0
	}
	if *exit != 0 && open == 0 {
		title = fmt.Sprintf("Test command exited with status %d", *exit)
		note = fmt.Sprintf("The test command exited with status %d, but no failing test explains it. Look for a build error, a crash or an unreadable report in the job log.", *exit)
	}
	return title, note, *exit == 0
}

// annotations returns one annotation for each test whose source file is
// known, most important first, and how many the limit left out.
func annotations(tests []store.RunTest, co source.Checkout) ([]annotation, int) {
	rank := func(t store.RunTest) int {
		switch {
		case t.Outcome != "failed":
			return 2
		case t.Muted():
			return 1
		}
		return 0
	}
	tests = slices.Clone(tests)
	slices.SortStableFunc(tests, func(a, b store.RunTest) int { return rank(a) - rank(b) })
	loc := source.NewLocator(co)
	var out []annotation
	more := 0
	for _, t := range tests {
		file, line, ok := loc.Failure(t.File, t.Key, t.Message)
		if !ok {
			continue
		}
		if len(out) == maxAnnotations {
			more++
			continue
		}
		title := t.Key
		if t.Variant != "" {
			title += " (" + t.Variant + ")"
		}
		msg := fmt.Sprintf("%s. %d of %d attempts failed.", label(t), t.FailedAttempts, t.Attempts)
		if t.Outcome != "failed" {
			msg = fmt.Sprintf("%s. Passed on retry after %d of %d attempts failed.", label(t), t.FailedAttempts, t.Attempts)
		}
		if t.Owner != "" {
			msg += " Owner: " + t.Owner + "."
		}
		if m := firstLine(t.Message, 200); m != "" {
			msg += "\n" + m
		}
		out = append(out, annotation{
			Path: file, StartLine: line, EndLine: line,
			Level: []string{"failure", "warning", "notice"}[rank(t)],
			Title: firstLine(title, maxTitleRunes), Message: msg, RawDetails: t.Message,
		})
	}
	return out, more
}
