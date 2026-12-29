package report

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/invincible2511/flaketrap/internal/source"
	"github.com/invincible2511/flaketrap/internal/store"
)

// Marker starts every run summary in markdown, so the GitHub Action can find
// and update its own pull request comment for a suite and variant.
func Marker(suite, variant string) string {
	return fmt.Sprintf("<!-- flaketrap suite=%s variant=%s -->", attrSafe(suite), attrSafe(variant))
}

// attrSafe keeps marker values to a plain character set, so a suite name
// cannot end the HTML comment early.
func attrSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '/', r == '-':
			return r
		}
		return '_'
	}, s)
}

// markup encodes HTML and markdown punctuation as character references,
// which markdown shows as text. Markdown inside an HTML tag such as <code>
// is still parsed, so HTML escaping alone would let a test name become a
// link or an image in the bot's comment.
var markup = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "|", "&#124;",
	`\`, "&#92;", "`", "&#96;", "*", "&#42;", "_", "&#95;", "[", "&#91;", "]", "&#93;", "~", "&#126;", "$", "&#36;",
	"://", "&#58;//", "www.", "www&#46;")

// code renders s as inline code in a markdown table cell.
func code(s string) string {
	if s == "" {
		return ""
	}
	return "<code>" + markup.Replace(s) + "</code>"
}

func writeMarkdown(w io.Writer, rows []store.TestStatus) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "No tests match.")
		return err
	}
	var b strings.Builder
	head, line := "| State |", "|---|"
	costs := costsKnown(rows)
	if costs {
		head, line = head+" Builds broken | Time lost |", line+"--:|--:|"
	}
	b.WriteString(head + " Score | Runs | Red | Mixed | Flips | Suite | Variant | Test | Owner |\n")
	b.WriteString(line + "--:|--:|--:|--:|--:|---|---|---|---|\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s |", r.State)
		if costs {
			c := cost(r)
			fmt.Fprintf(&b, " %d | %s |", c.BuildsBroken, c.Lost())
		}
		fmt.Fprintf(&b, " %.2f | %d | %d | %d | %d | %s | %s | %s | %s |\n", r.Score, r.Runs, r.RedRuns,
			r.MixedCommits, r.Flips, code(r.Suite), code(r.Variant), code(r.Key), code(r.Owner))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// maxMarkdown keeps a summary under GitHub's 65535 characters for comments
// and check runs, with room for the lines after the table.
const maxMarkdown = 60_000

// RunOptions configure WriteRun. BaseURL, when set, links the run and
// tests to the web UI. The other fields are for the github-check format.
type RunOptions struct {
	BaseURL string
	// HeadSHA is the commit to attach the check run to, if it is not the
	// commit the run was stored with.
	HeadSHA string
	// ExitCode is the test command's status after quarantine; nil decides
	// from the failures alone.
	ExitCode *int
	Checkout source.Checkout
}

// WriteRun renders one run summary as text, json, markdown or github-check.
func WriteRun(w io.Writer, format string, sum store.RunSummary, opt RunOptions) error {
	switch format {
	case "json":
		if sum.Tests == nil {
			sum.Tests = []store.RunTest{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(sum)
	case "markdown":
		return writeRunMarkdown(w, sum, opt)
	case "text", "":
		return writeRunText(w, sum)
	case "github-check":
		return writeCheck(w, sum, opt)
	}
	return fmt.Errorf("report: unknown format %q (want text, json, markdown or github-check)", format)
}

const pendingNote = "The server has not scored this run yet, so states may be out of date."

type runCounts struct {
	failed, muted, broken, newError, retried int
}

func countRun(sum store.RunSummary) runCounts {
	var c runCounts
	for _, t := range sum.Tests {
		if t.Outcome != "failed" {
			c.retried++
			continue
		}
		c.failed++
		switch {
		case t.Muted():
			c.muted++
		case t.BrokenAnywhere && t.Quarantined != "":
			c.broken++
		case t.NewError():
			c.newError++
		}
	}
	return c
}

func label(t store.RunTest) string {
	state := string(t.State)
	if state == "" {
		state = "not scored"
	}
	switch {
	case t.Muted():
		return state + ", quarantined"
	case t.BrokenAnywhere && t.Quarantined != "":
		return state + ", quarantined but not muted"
	case t.NewError():
		return state + ", quarantined, but this error is new"
	case t.Known:
		return state + ", known flaky error"
	}
	return state
}

func writeRunText(w io.Writer, sum store.RunSummary) error {
	r := sum.Run
	c := countRun(sum)
	fmt.Fprintf(w, "run %d (%s", r.ID, r.Suite)
	if r.Variant != "" {
		fmt.Fprintf(w, ", %s", r.Variant)
	}
	fmt.Fprintf(w, "): %d tests, %d failed, %d quarantined, %d passed on retry\n", r.Total, c.failed, c.muted, c.retried)
	if sum.Pending {
		fmt.Fprintln(w, "  "+pendingNote)
	}
	for _, t := range sum.Tests {
		outcome := "FAILED "
		if t.Outcome != "failed" {
			outcome = "RETRIED"
		}
		fmt.Fprintf(w, "  %s %s [%s] %d/%d attempts failed", outcome, t.Key, label(t), t.FailedAttempts, t.Attempts)
		if t.Variant != "" {
			fmt.Fprintf(w, " (%s)", t.Variant)
		}
		if t.Owner != "" {
			fmt.Fprintf(w, ", owner %s", t.Owner)
		}
		if m := firstLine(t.Message, 80); m != "" {
			fmt.Fprintf(w, ": %s", m)
		}
		fmt.Fprintln(w)
	}
	return nil
}

func writeRunMarkdown(w io.Writer, sum store.RunSummary, opt RunOptions) error {
	r := sum.Run
	c := countRun(sum)
	base := strings.TrimRight(opt.BaseURL, "/")
	var b strings.Builder
	b.WriteString(Marker(r.Suite, r.Variant) + "\n")
	title := "flaketrap: " + code(r.Suite)
	if r.Variant != "" {
		title += " (" + code(r.Variant) + ")"
	}
	fmt.Fprintf(&b, "### %s\n\n", title)
	runRef := fmt.Sprintf("Run %d", r.ID)
	if base != "" {
		runRef = fmt.Sprintf("[Run %d](%s/runs/%d)", r.ID, base, r.ID)
	}
	fmt.Fprintf(&b, "%s: %d tests, %d failed", runRef, r.Total, c.failed)
	if r.SHA != "" {
		fmt.Fprintf(&b, " at %s", code(shortSHA(r.SHA)))
	}
	b.WriteString(".\n\n")
	if r.InfraExcluded {
		b.WriteString("80% or more of the tests failed, so this run is treated as an infrastructure failure and is not scored.\n\n")
	}
	if sum.Pending {
		b.WriteString(pendingNote + "\n\n")
	}
	switch {
	case c.failed == 0 && c.retried == 0:
		b.WriteString("No test failed.\n")
	case c.failed == 1 && c.muted == 1:
		b.WriteString("**The only failure is a quarantined test.**\n\n")
	case c.failed > 0 && c.muted == c.failed:
		fmt.Fprintf(&b, "**All %d failures are quarantined tests.**\n\n", c.failed)
	case c.failed > 0:
		fmt.Fprintf(&b, "**%d of %d failures are not muted by quarantine.**\n\n", c.failed-c.muted, c.failed)
	}
	switch {
	case c.broken == 1:
		b.WriteString("1 quarantined test is now BROKEN, failing every attempt, so it is no longer muted. Fix it or delete it.\n\n")
	case c.broken > 1:
		fmt.Fprintf(&b, "%d quarantined tests are now BROKEN, failing every attempt, so they are no longer muted. Fix them or delete them.\n\n", c.broken)
	}
	switch {
	case c.newError == 1:
		b.WriteString("1 quarantined test failed with an error it never had before, so it is not muted. Check whether this change broke it.\n\n")
	case c.newError > 1:
		fmt.Fprintf(&b, "%d quarantined tests failed with errors they never had before, so they are not muted. Check whether this change broke them.\n\n", c.newError)
	}
	if len(sum.Tests) > 0 {
		owned := slices.ContainsFunc(sum.Tests, func(t store.RunTest) bool { return t.Owner != "" })
		if owned {
			b.WriteString("| Result | Test | Owner | Variant | State | Failed attempts | Failure |\n")
			b.WriteString("|---|---|---|---|---|--:|---|\n")
		} else {
			b.WriteString("| Result | Test | Variant | State | Failed attempts | Failure |\n")
			b.WriteString("|---|---|---|---|--:|---|\n")
		}
		for i, t := range sum.Tests {
			result := "failed"
			if t.Outcome != "failed" {
				result = "passed on retry"
			}
			key := code(t.Key)
			if base != "" {
				key = fmt.Sprintf("[%s](%s/tests/%d)", key, base, t.TestID)
			}
			if owned {
				// As code, so that a comment does not mention the owner.
				key += " | " + code(t.Owner)
			}
			row := fmt.Sprintf("| %s | %s | %s | %s | %d/%d | %s |\n", result, key, code(t.Variant), label(t),
				t.FailedAttempts, t.Attempts, code(firstLine(t.Message, 120)))
			if b.Len()+len(row) > maxMarkdown {
				fmt.Fprintf(&b, "\n%d more tests are not shown.\n", len(sum.Tests)-i)
				break
			}
			b.WriteString(row)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func shortSHA(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
