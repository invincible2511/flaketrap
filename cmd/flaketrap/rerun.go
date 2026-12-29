package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
)

// rerunFlags say how to run failed tests again.
type rerunFlags struct {
	command, format *string
	attempts, limit *int
}

func addRerunFlags(fs *flag.FlagSet) *rerunFlags {
	return &rerunFlags{
		command:  fs.String("rerun", "", "shell `command` that runs the failed tests again; it gets them as \"$@\""),
		format:   fs.String("rerun-format", "", "test `runner` that \"$@\" is for: "+strings.Join(quarantine.SelectFormats, ", ")),
		attempts: fs.Int("rerun-attempts", 1, fmt.Sprintf("run failed tests again at most this many `times`, up to %d", api.MaxReruns)),
		limit:    fs.Int("rerun-limit", 20, "do not run tests again when more than this `number` failed"),
	}
}

func (r *rerunFlags) check() error {
	if *r.command == "" {
		if *r.format != "" {
			return usagef("run: -rerun-format needs -rerun")
		}
		return nil
	}
	if !strings.Contains(*r.command, "$@") && !strings.Contains(*r.command, "$*") {
		return usagef(`run: the -rerun command must contain "$@", which stands for the failed tests`)
	}
	if !slices.Contains(quarantine.SelectFormats, *r.format) {
		return usagef("run: -rerun needs -rerun-format with one of %s", strings.Join(quarantine.SelectFormats, ", "))
	}
	if *r.attempts < 1 || *r.attempts > api.MaxReruns {
		return usagef("run: -rerun-attempts must be between 1 and %d", api.MaxReruns)
	}
	if *r.limit < 1 {
		return usagef("run: -rerun-limit must be at least 1")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		return usagef("run: -rerun needs sh, which is not in PATH; on Windows it comes with Git")
	}
	return nil
}

// reports are the results of a run and the files they came from.
type reports struct {
	files   []string
	reruns  [][]string
	results []junit.Result
	skipped int
	// took is how long the command and its reruns took, if they were timed.
	took time.Duration
	// dir holds copies of the files, if any were made.
	dir string
}

func (r *reports) cleanUp() {
	if r.dir != "" {
		_ = os.RemoveAll(r.dir)
	}
}

// rerun runs the failed tests that rules does not mute again, until they
// pass or the attempts are used up. It leaves copies of all reports in a new
// directory, because a runner may write the next ones to the same place.
func (a *app) rerun(ctx context.Context, f *rerunFlags, glob string, opt junit.Options, rules map[string]muteRule, rep *reports) error {
	dir, err := os.MkdirTemp("", "flaketrap-reports-")
	if err != nil {
		return err
	}
	rep.dir = dir
	if err := a.checkReports(rep.files, opt); err != nil {
		return err
	}
	for try := 1; try <= *f.attempts && ctx.Err() == nil; try++ {
		var tests []junit.Result
		for _, r := range rep.results {
			if why := unresolved(r, rules, true); why != "" {
				tests = append(tests, r)
			}
		}
		if len(tests) == 0 {
			return nil
		}
		if len(tests) > *f.limit {
			fmt.Fprintf(a.stderr, "flaketrap: %d tests failed or did not run, more than -rerun-limit %d; not running them again\n", len(tests), *f.limit)
			return nil
		}
		args, left, err := quarantine.Select(*f.format, tests)
		if err != nil {
			return err
		}
		for _, t := range left {
			fmt.Fprintf(a.stderr, "flaketrap: cannot run %s on its own; it stays failed\n", t.Key)
		}
		if len(args) == 0 {
			return nil
		}
		if try == 1 {
			first, err := saveReports(rep.files, filepath.Join(dir, "0"))
			if err != nil {
				return err
			}
			rep.files = first
		}
		fmt.Fprintf(a.stderr, "flaketrap: running %d tests again (%d of %d)\n", len(tests)-len(left), try, *f.attempts)
		script := filepath.Join(dir, "rerun-"+strconv.Itoa(try)+".sh")
		if err := os.WriteFile(script, []byte(rerunScript(*f.command, args)), 0o600); err != nil {
			return err
		}
		before := snapshot(glob)
		code, err := a.exec(ctx, []string{"sh", filepath.ToSlash(script)})
		if err != nil {
			return err
		}
		files, again, _, err := a.freshReports(glob, before, opt, false)
		if err != nil {
			return err
		}
		if err := a.checkReports(files, opt); err != nil {
			return err
		}
		if code != 0 && !slices.ContainsFunc(again, func(r junit.Result) bool { return r.Outcome == junit.Failed }) {
			return fmt.Errorf("the command failed with status %d but no test case did", code)
		}
		if files, err = saveReports(files, filepath.Join(dir, strconv.Itoa(try))); err != nil {
			return err
		}
		rep.reruns = append(rep.reruns, files)
		rep.results = junit.Rerun(rep.results, again)
	}
	return nil
}

// rerunScript sets "$@" to args for command. As arguments of sh they would
// not survive on Windows, where Git's sh splits its command line by rules of
// its own.
func rerunScript(command string, args []string) string {
	var b strings.Builder
	b.WriteString("set --")
	for _, arg := range args {
		b.WriteString(" " + quarantine.ShellQuote(arg))
	}
	return b.String() + "\n" + command + "\n"
}

// unresolved says why a result keeps the build red, or returns "". When
// strict, which reruns need, tests that did not run count too.
func unresolved(r junit.Result, rules map[string]muteRule, strict bool) string {
	rule, quarantined := rules[r.Key]
	switch {
	case strict && r.NotRun:
		return "did not run"
	case r.Outcome != junit.Failed:
		return ""
	case strict && r.Crashed:
		return "crashed, so other tests may not have run"
	case !quarantined:
		return "failed"
	case !rule.covers(r):
		return "quarantined, but this error is new"
	}
	return ""
}

// checkReports refuses reports that disagree about a test. They come from
// different environments, and a rerun could not tell which one it repeats.
func (a *app) checkReports(files []string, opt junit.Options) error {
	type test struct{ key, file, variant string }
	seen := map[test]junit.Outcome{}
	for _, f := range files {
		rs, err := parseFile(f, opt)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Outcome == junit.Skipped {
				continue
			}
			t := test{r.Key, r.File, r.Variant}
			if old, ok := seen[t]; ok && old != r.Outcome {
				return fmt.Errorf("%s failed in one report and passed in another; use one flaketrap run per environment", r.Key)
			}
			seen[t] = r.Outcome
		}
	}
	return nil
}

// saveReports copies files into the new directory dir, each to its own
// directory because names repeat, and returns the copies.
func saveReports(files []string, dir string) ([]string, error) {
	out := make([]string, 0, len(files))
	for i, f := range files {
		to := filepath.Join(dir, strconv.Itoa(i), filepath.Base(f))
		if err := saveReport(f, to); err != nil {
			return nil, fmt.Errorf("keep report: %w", err)
		}
		out = append(out, to)
	}
	return out, nil
}

func saveReport(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
