// Package report renders test statuses and run summaries as text, JSON or
// markdown.
package report

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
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
	costs := costsKnown(rows)
	head := "STATE\t"
	if costs {
		head += "BUILDS\tLOST\t"
	}
	fmt.Fprintln(tw, head+"SCORE\tRUNS\tRED\tMIXED\tFLIPS\tSUITE\tVARIANT\tTEST\tOWNER\tLAST FAILURE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t", r.State)
		if costs {
			c := cost(r)
			fmt.Fprintf(tw, "%d\t%s\t", c.BuildsBroken, cmp.Or(c.Lost(), "-"))
		}
		fmt.Fprintf(tw, "%.2f\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\n",
			r.Score, r.Runs, r.RedRuns, r.MixedCommits, r.Flips,
			r.Suite, cmp.Or(r.Variant, "-"), r.Key, cmp.Or(r.Owner, "-"), firstLine(r.LastFailure, 60))
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("report: write text: %w", err)
	}
	return nil
}

// costsKnown is false for reports without a database and for older servers,
// where a 0 would be wrong.
func costsKnown(rows []store.TestStatus) bool {
	return slices.ContainsFunc(rows, func(r store.TestStatus) bool { return r.Cost != nil })
}

func cost(r store.TestStatus) store.Cost {
	if r.Cost == nil {
		return store.Cost{}
	}
	return *r.Cost
}

func firstLine(s string, max int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.ReplaceAll(s, "\t", " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-3]) + "..."
}
