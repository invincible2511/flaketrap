package main

import (
	"context"
	"strings"

	"github.com/invincible2511/flaketrap/internal/report"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func (a *app) report(ctx context.Context, args []string) error {
	fs := a.newFlagSet("report", `report [flags]

Re-scores every test with results in the last 14 days, saves the new
statuses, and lists the tests in the chosen states with their evidence:
score, runs, red runs, mixed commits (a commit with both a failed and a
passed attempt) and flips (pass/fail changes between runs on a protected
branch).`)
	var (
		db        = fs.String("db", envOr(a.getenv, "FLAKETRAP_DB", "flaketrap.db"), "SQLite database `path` (env FLAKETRAP_DB)")
		suite     = fs.String("suite", "", "only this suite `name`")
		format    = fs.String("format", "text", "output `format`: text or json")
		states    = fs.String("state", "flaky,broken", "comma-separated `states` to list: flaky, broken, healthy, new, inactive, or all")
		protected = fs.String("protected", "main,master", "comma-separated protected branch `patterns`, for example main,release/*")
		at        = fs.String("now", "", "evaluate as of this RFC 3339 `time` (default now)")
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("report: unexpected arguments %q", fs.Args())
	}
	now, err := parseTime("now", *at, a.now().UTC())
	if err != nil {
		return err
	}
	want, err := parseStates(*states)
	if err != nil {
		return err
	}
	if *format != "text" && *format != "json" {
		return usagef("report: -format must be text or json")
	}

	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := st.Rescore(ctx, now, score.DefaultConfig(), store.ProtectedBranches(splitList(*protected)))
	if err != nil {
		return err
	}
	a.log.Debug("rescored", "statuses", n)
	rows, err := st.Statuses(ctx, store.Filter{Suite: *suite, States: want})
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
