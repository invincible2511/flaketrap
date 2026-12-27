package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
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
what the GitHub Action posts on pull requests, and -format github-check
prints the request bodies for a GitHub check run, one per line: create it
with the first and update it with the rest. Its annotations point at files
tracked by git in the current directory. With -server the data
comes from a flaketrap server, which scores in the background.`)
	var (
		db        = a.dbFlag(fs, "")
		srv       = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` (env FLAKETRAP_SERVER)")
		tok       = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		runID     = fs.Int64("run", 0, "summarise this run `ID`")
		runIDFile = fs.String("run-file", "", "summarise the run whose ID is in this `file` (written by -run-id-file)")
		baseURL   = fs.String("base-url", a.getenv("FLAKETRAP_PUBLIC_URL"), "public UI `URL` for links in markdown (env FLAKETRAP_PUBLIC_URL)")
		repo      = fs.String("repo", "", "only this repository `owner/name`")
		suite     = fs.String("suite", "", "only this suite `name`")
		format    = fs.String("format", "text", "output `format`: text, json, markdown, or github-check with -run")
		headSHA   = fs.String("head-sha", "", "github-check: `commit` to attach the check run to (default the run's own)")
		exitFlag  = fs.String("exit-code", "", "github-check: `status` of the test command after quarantine; decides whether the check passes")
		states    = fs.String("state", "flaky,broken", "comma-separated `states` to list: flaky, broken, healthy, new, inactive, or all")
		protected = fs.String("protected", "main,master", "comma-separated protected branch `patterns`, for example main,release/*")
		wait      = fs.Duration("wait", time.Minute, "with -run and -server: how long to wait until the run is scored")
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
	switch *format {
	case "text", "json", "markdown", "github-check":
	default:
		return usagef("report: -format must be text, json, markdown or github-check")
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
	opt := report.RunOptions{BaseURL: *baseURL, HeadSHA: *headSHA}
	if *format == "github-check" {
		if *runID == 0 {
			return usagef("report: -format github-check needs -run or -run-file")
		}
		if *exitFlag != "" {
			code, err := strconv.Atoi(*exitFlag)
			if err != nil {
				return usagef("report: -exit-code must be a number")
			}
			opt.ExitCode = &code
		}
		if opt.Checkout, err = checkout(ctx); err != nil {
			a.log.Warn("no annotations: could not list the files of this git checkout", "err", err)
		}
	}
	if *srv != "" {
		c := a.client(*srv, *tok)
		if *runID != 0 {
			sum, err := scoredSummary(ctx, c, *runID, *wait)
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
		if err := st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
			_, err := st.RescoreRuns(ctx, []int64{*runID}, now, score.DefaultConfig(), prot)
			return err
		}); err != nil {
			return err
		}
		sum, err := st.RunSummary(ctx, *runID, now)
		if err != nil {
			return err
		}
		return report.WriteRun(a.stdout, *format, sum, opt)
	}
	if err := st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
		n, err := st.Rescore(ctx, now, score.DefaultConfig(), prot)
		a.log.Debug("rescored", "statuses", n)
		return err
	}); err != nil {
		return err
	}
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

const pollEvery = 2 * time.Second

// scoredSummary asks again while the server is busy with a longer rescore.
// After wait it returns what there is, marked pending.
func scoredSummary(ctx context.Context, c *api.Client, runID int64, wait time.Duration) (store.RunSummary, error) {
	deadline := time.Now().Add(wait)
	for {
		sum, err := c.RunSummary(ctx, runID)
		if err != nil || !sum.Pending || time.Now().Add(pollEvery).After(deadline) {
			return sum, err
		}
		select {
		case <-ctx.Done():
			return sum, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// checkout lists the git working tree around the current directory.
func checkout(ctx context.Context) (report.Checkout, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", args...).Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
		}
		return string(out), err
	}
	var co report.Checkout
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return co, err
	}
	dir, err := git("rev-parse", "--show-prefix")
	if err != nil {
		return co, err
	}
	files, err := git("ls-files", "-z", "--full-name", ":/")
	if err != nil {
		return co, err
	}
	co.Root, co.Dir = strings.TrimSpace(root), strings.TrimSpace(dir)
	co.Files = strings.Split(strings.TrimSuffix(files, "\x00"), "\x00")
	return co, nil
}
