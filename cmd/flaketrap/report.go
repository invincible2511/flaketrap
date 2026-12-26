package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/invincible2511/flaketrap/internal/report"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func (a *app) report(ctx context.Context, args []string) error {
	fs := a.newFlagSet("report", `report [flags]
       flaketrap report -run ID [flags]

Re-scores every test with results in the last 14 days, saves the new
statuses, and lists the tests in the chosen states with their evidence:
score, runs, red runs, mixed commits (a commit with both a failed and a
passed attempt) and flips (pass/fail changes between runs on a protected
branch). With -run it summarises one run instead: every test that failed
an attempt, its state and whether it is quarantined. -format markdown is
what the GitHub Action posts on pull requests. With -server the data
comes from a flaketrap server, which scores in the background.`)
	var (
		db        = fs.String("db", envOr(a.getenv, "FLAKETRAP_DB", "flaketrap.db"), "SQLite database `path` (env FLAKETRAP_DB)")
		srv       = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` (env FLAKETRAP_SERVER)")
		tok       = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		runID     = fs.Int64("run", 0, "summarise this run `ID`")
		runIDFile = fs.String("run-file", "", "summarise the run whose ID is in this `file` (written by -run-id-file)")
		baseURL   = fs.String("base-url", a.getenv("FLAKETRAP_PUBLIC_URL"), "public UI `URL` for links in markdown (env FLAKETRAP_PUBLIC_URL)")
		repo      = fs.String("repo", "", "only this repository `owner/name`")
		suite     = fs.String("suite", "", "only this suite `name`")
		format    = fs.String("format", "text", "output `format`: text, json or markdown")
		states    = fs.String("state", "flaky,broken", "comma-separated `states` to list: flaky, broken, healthy, new, inactive, or all")
		protected = fs.String("protected", "main,master", "comma-separated protected branch `patterns`, for example main,release/*")
		at        = fs.String("now", "", "evaluate as of this RFC 3339 `time` (default now)")
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		// Not echoed: a -token after a stray argument lands here.
		return usagef("report: takes no arguments, got %d", fs.NArg())
	}
	now, err := parseTime("now", *at, a.now().UTC())
	if err != nil {
		return err
	}
	want, err := parseStates(*states)
	if err != nil {
		return err
	}
	if *format != "text" && *format != "json" && *format != "markdown" {
		return usagef("report: -format must be text, json or markdown")
	}
	if *runIDFile != "" {
		b, err := os.ReadFile(*runIDFile)
		if err != nil {
			return err
		}
		if *runID, err = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err != nil || *runID <= 0 {
			return fmt.Errorf("report: %s does not hold a run ID", *runIDFile)
		}
	}
	opt := report.RunOptions{BaseURL: *baseURL}
	if *srv != "" {
		c := a.client(*srv, *tok)
		if *runID != 0 {
			sum, err := c.RunSummary(ctx, *runID)
			if err != nil {
				return err
			}
			return report.WriteRun(a.stdout, *format, sum, opt)
		}
		var names []string
		for _, st := range want {
			names = append(names, string(st))
		}
		if want == nil {
			names = []string{"all"}
		}
		rows, err := c.Tests(ctx, *repo, *suite, names)
		if err != nil {
			return err
		}
		return report.Write(a.stdout, *format, rows)
	}

	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	prot := store.ProtectedBranches(splitList(*protected))
	if *runID != 0 {
		if _, err := st.RescoreRuns(ctx, []int64{*runID}, now, score.DefaultConfig(), prot); err != nil {
			return err
		}
		sum, err := st.RunSummary(ctx, *runID, now)
		if err != nil {
			return err
		}
		return report.WriteRun(a.stdout, *format, sum, opt)
	}
	n, err := st.Rescore(ctx, now, score.DefaultConfig(), prot)
	if err != nil {
		return err
	}
	a.log.Debug("rescored", "statuses", n)
	rows, err := st.Statuses(ctx, store.Filter{Repo: *repo, Suite: *suite, States: want})
	if err != nil {
		return err
	}
	return report.Write(a.stdout, *format, rows)
}

func parseStates(s string) ([]score.State, error) {
	var out []score.State
	for _, p := range splitList(s) {
		switch st := score.State(strings.ToUpper(p)); st {
		case score.Flaky, score.Broken, score.Healthy, score.New, score.Inactive:
			out = append(out, st)
		case "ALL":
			return nil, nil
		default:
			return nil, usagef("-state: unknown state %q", p)
		}
	}
	if len(out) == 0 {
		return nil, usagef("-state: no states given")
	}
	return out, nil
}

func stateSet(states []score.State) func(score.State) bool {
	return func(s score.State) bool {
		if states == nil {
			return true
		}
		for _, w := range states {
			if w == s {
				return true
			}
		}
		return false
	}
}
