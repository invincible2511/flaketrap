// Package report renders test statuses and run summaries as text, JSON or
// markdown.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/invincible2511/flaketrap/internal/store"
)

// Write renders rows in format "text", "json" or "markdown".
func Write(w io.Writer, format string, rows []store.TestStatus) error {
	switch format {
	case "json":
		return writeJSON(w, rows)
	case "markdown":
		return writeMarkdown(w, rows)
	case "text", "":
		return writeText(w, rows)
	}
	return fmt.Errorf("report: unknown format %q (want text, json or markdown)", format)
}

func writeJSON(w io.Writer, rows []store.TestStatus) error {
	if rows == nil {
		rows = []store.TestStatus{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(struct {
		Tests []store.TestStatus `json:"tests"`
	}{rows}); err != nil {
		return fmt.Errorf("report: encode json: %w", err)
	}
	return nil
}

func writeText(w io.Writer, rows []store.TestStatus) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "No tests match.")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATE\tSCORE\tRUNS\tRED\tMIXED\tFLIPS\tSUITE\tVARIANT\tTEST\tLAST FAILURE")
	for _, r := range rows {
		variant := r.Variant
		if variant == "" {
			variant = "-"
		}
		fmt.Fprintf(tw, "%s\t%.2f\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\n",
			r.State, r.Score, r.Runs, r.RedRuns, r.MixedCommits, r.Flips,
			r.Suite, variant, r.Key, firstLine(r.LastFailure, 60))
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("report: write text: %w", err)
	}
	return nil
}

func firstLine(s string, max int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.ReplaceAll(s, "\t", " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-3]) + "..."
}
