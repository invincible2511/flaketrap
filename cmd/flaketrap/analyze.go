package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/report"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

const runMetaFile = "flaketrap-run.json"

// runMeta is the optional flaketrap-run.json in a run directory.
type runMeta struct {
	SHA     string    `json:"sha"`
	Branch  string    `json:"branch"`
	PR      int       `json:"pr"`
	Time    time.Time `json:"time"`
	Variant string    `json:"variant"`
}

type runInput struct {
	name  string
	files []string
	meta  runMeta
}

func (a *app) analyze(ctx context.Context, args []string) error {
	fs := a.newFlagSet("analyze", `analyze [flags] DIR|FILE...

Scores JUnit reports across runs without a database or server.

Each FILE is one run. In a DIR, every subdirectory is one run (all *.xml
files below it) and every *.xml file directly inside is one run. A directory
that holds a flaketrap-run.json file is a single run; that file may set
{"sha", "branch", "pr", "time", "variant"}. Without it a run is its own
commit on a protected branch, timed by its newest file. Runs that share a
SHA are compared for mixed results, so set "sha" to catch retries across
CI attempts.`)
	var (
		suite  = fs.String("suite", "default", "suite `name` used in the output")
		format = fs.String("format", "text", "output `format`: text or json")
		states = fs.String("state", "flaky,broken", "comma-separated `states` to list: flaky, broken, healthy, new, inactive, or all")
		at     = fs.String("now", "", "evaluate as of this RFC 3339 `time` (default the newest run)")
		prot   = fs.String("protected", "main,master", "comma-separated protected branch `patterns`; a run without a branch counts as main")
		strip  listFlag
		redact listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usagef("analyze: no directories or files given")
	}
	want, err := parseStates(*states)
	if err != nil {
		return err
	}
	if *format != "text" && *format != "json" {
		return usagef("analyze: -format must be text or json")
	}
	opt, err := parseOptions(strip, redact)
	if err != nil {
		return err
	}
	protected := store.ProtectedBranches(splitList(*prot))
	runs, err := collectRuns(fs.Args())
	if err != nil {
		return fmt.Errorf("analyze: %w", err)
	}
	if len(runs) == 0 {
		return errors.New("analyze: no JUnit XML files found")
	}
	var latest time.Time
	for _, r := range runs {
		if r.meta.Time.After(latest) {
			latest = r.meta.Time
		}
	}
	now, err := parseTime("now", *at, latest)
	if err != nil {
		return err
	}

	type key struct{ key, variant string }
	type series struct {
		row     store.TestStatus
		obs     []score.Observation
		lastBad time.Time
	}
	all := map[key]*series{}
	failedRuns := 0
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		results, _, err := a.parseFiles(run.files, opt)
		if err != nil {
			a.log.Warn("skipping run with no readable reports", "run", run.name)
			if failedRuns++; failedRuns == len(runs) {
				return fmt.Errorf("analyze: %w", err)
			}
			continue
		}
		total, failed := 0, 0
		for _, r := range results {
			if r.Outcome != junit.Skipped {
				total++
			}
			if r.Outcome == junit.Failed {
				failed++
			}
		}
		infra := score.InfraExcluded(total, failed)
		for _, r := range results {
			k := key{r.Key, store.JoinVariant(run.meta.Variant, r.Variant)}
			s := all[k]
			if s == nil {
				s = &series{row: store.TestStatus{Suite: *suite, Key: r.Key, Classname: r.Classname,
					Name: r.Name, File: r.File, Variant: k.variant}}
				all[k] = s
			}
			s.obs = append(s.obs, score.Observation{
				RunID: run.name, SHA: run.meta.SHA, Branch: run.meta.Branch,
				Protected: protected(run.meta.Branch, run.meta.PR), Time: run.meta.Time,
				Attempts: r.Attempts, FailedAttempts: r.FailedAttempts, InfraExcluded: infra,
			})
			if r.Message != "" && !run.meta.Time.Before(s.lastBad) {
				s.row.LastFailure, s.lastBad = r.Message, run.meta.Time
			}
		}
	}

	keep := stateSet(want)
	var rows []store.TestStatus
	for _, s := range all {
		s.row.Status = score.Evaluate(s.obs, nil, now, score.DefaultConfig())
		if keep(s.row.State) {
			rows = append(rows, s.row)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Rank != b.Rank {
			return a.Rank > b.Rank
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Variant < b.Variant
	})
	a.log.Debug("analyzed", "runs", len(runs), "tests", len(all))
	return report.Write(a.stdout, *format, rows)
}

func collectRuns(paths []string) ([]runInput, error) {
	var runs []runInput
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			r, err := newRun(p, []string{p}, "")
			if err != nil {
				return nil, err
			}
			runs = append(runs, r)
			continue
		}
		if _, err := os.Stat(filepath.Join(p, runMetaFile)); err == nil {
			r, err := dirRun(p)
			if err != nil {
				return nil, err
			}
			runs = append(runs, r)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			full := filepath.Join(p, e.Name())
			switch {
			case e.IsDir():
				r, err := dirRun(full)
				if err != nil {
					return nil, err
				}
				if len(r.files) > 0 {
					runs = append(runs, r)
				}
			case strings.EqualFold(filepath.Ext(e.Name()), ".xml"):
				r, err := newRun(full, []string{full}, "")
				if err != nil {
					return nil, err
				}
				runs = append(runs, r)
			}
		}
	}
	return runs, nil
}

func dirRun(dir string) (runInput, error) {
	files, err := xmlFilesUnder(dir)
	if err != nil {
		return runInput{}, err
	}
	return newRun(dir, files, filepath.Join(dir, runMetaFile))
}

// newRun fills defaults: the run is its own commit on a protected branch,
// timed by its newest file.
func newRun(name string, files []string, metaPath string) (runInput, error) {
	r := runInput{name: filepath.ToSlash(name), files: files}
	if metaPath != "" {
		b, err := os.ReadFile(metaPath)
		switch {
		case err == nil:
			if err := json.Unmarshal(b, &r.meta); err != nil {
				return r, fmt.Errorf("read %s: %w", metaPath, err)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return r, fmt.Errorf("read %s: %w", metaPath, err)
		}
	}
	if r.meta.SHA == "" {
		r.meta.SHA = "run:" + r.name
	}
	if r.meta.Branch == "" && r.meta.PR == 0 {
		r.meta.Branch = "main"
	}
	if r.meta.Time.IsZero() {
		for _, f := range files {
			if info, err := os.Stat(f); err == nil && info.ModTime().After(r.meta.Time) {
				r.meta.Time = info.ModTime().UTC()
			}
		}
	}
	r.meta.Time = r.meta.Time.UTC()
	return r, nil
}
