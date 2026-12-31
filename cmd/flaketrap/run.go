package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
	"github.com/invincible2511/flaketrap/internal/store"
)

// exitCode makes the CLI exit with a given status without logging an
// error: run passes through the wrapped command's status.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (a *app) runCmd(ctx context.Context, args []string) error {
	fs := a.newFlagSet("run", `run -suite NAME -junit GLOB [flags] -- COMMAND [ARGS...]

Runs a test command and keeps its exit status, except in one case: when the
command failed, its JUnit reports parsed, and every failure is muted by
quarantine, run exits 0. In the default mode, mute-known, quarantine mutes
only errors the test is known for. BROKEN tests are never muted, and a
build error, a crash or a suite that failed without running its test cases
keeps the failure. FLAKETRAP_TOKEN and GH_TOKEN are removed
from the command's environment.

The quarantine list comes from -server; if the server cannot be reached,
or no server is set, from the committed -quarantine file. With neither,
the original status stands. Reports are uploaded when -ingest is set.
Without -sha and outside a known CI, the commit and branch are those of your
git clone, if it has no uncommitted changes.

With -rerun, the failed tests that quarantine does not mute run again, and
run exits 0 when each of them passes and nothing new fails. A test that passes this way is still
recorded as flaky. For example:

  flaketrap run -suite api -junit 'reports/*.xml' -ingest \
    -rerun 'pytest --junitxml=reports/unit.xml "$@"' -rerun-format pytest \
    -- pytest --junitxml=reports/unit.xml`)
	f := a.addUploadFlags(fs)
	var (
		junitGlob = fs.String("junit", "", "`glob` of the JUnit reports the command writes (required)")
		qfile     = fs.String("quarantine", quarantine.DefaultPath, "committed quarantine `file` used without a reachable server")
		ingest    = fs.Bool("ingest", false, "also store the run (in -db, or on -server)")
		again     = addRerunFlags(fs)
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := a.parseUploadFlags("run", f)
	if err != nil {
		return err
	}
	if *junitGlob == "" {
		return usagef("run: -junit is required")
	}
	if fs.NArg() == 0 {
		return usagef("run: no command given; put it after --")
	}
	if err := again.check(); err != nil {
		return err
	}

	before := snapshot(*junitGlob)
	if m.ci.SHA == "" && m.ci.Branch == "" && m.ci.PR == 0 && *ingest {
		if m.ci.SHA, m.ci.Branch = localCommit(ctx, before); m.ci.SHA == "" {
			fmt.Fprintln(a.stderr, "flaketrap: this is no commit without changes, so the run is stored without one; that is weak evidence for flaky tests")
		}
	}
	start := time.Now()
	code, err := a.exec(ctx, fs.Args())
	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	rep := reports{took: time.Since(start)}
	defer rep.cleanUp()
	var perr error
	rep.files, rep.results, rep.skipped, perr = a.freshReports(*junitGlob, before, m.opt, true)
	firstFailed := failedTests(rep.results)
	var (
		rules  map[string]muteRule
		source string
		rerr   error
	)
	if code != 0 && perr == nil {
		// Before the upload, because this run must not make its own errors
		// known.
		rules, source, rerr = a.muteRules(ctx, f, m, *qfile)
	}
	if code != 0 && perr == nil && *again.command != "" {
		if errors.Is(rerr, errNoList) {
			// Rerunning works without quarantine too.
			rerr = nil
		}
		if err := a.rerun(ctx, again, *junitGlob, m.opt, rules, &rep); err != nil {
			a.log.Warn("could not run the failed tests again; they stay failed", "err", err)
		}
		rep.took = time.Since(start)
	}
	if *ingest && len(rep.files) > 0 {
		s, err := a.storeRun(ctx, f, m, rep)
		if err != nil {
			a.log.Warn("could not store the run; the exit status is unaffected", "err", err)
		} else if err := a.reportStored(f, s); err != nil {
			a.log.Warn("could not record the run ID", "err", err)
		}
	}
	if code == 0 {
		return nil
	}
	keep := func(reason string) error {
		fmt.Fprintf(a.stderr, "flaketrap: %s; keeping exit status %d\n", reason, code)
		return exitCode(code)
	}
	if perr != nil {
		return keep("no usable JUnit report (" + perr.Error() + ")")
	}
	if len(firstFailed) == 0 {
		return keep("the command failed but no test case did (build error or crash?)")
	}
	strict := *again.command != ""
	var failing []junit.Result
	passed := 0
	for _, r := range rep.results {
		if r.Outcome == junit.Failed || strict && r.NotRun {
			failing = append(failing, r)
		} else if r.Outcome == junit.Passed && firstFailed[testVariant{r.Key, r.Variant}] {
			passed++
		}
	}
	if len(rep.reruns) > 0 {
		fmt.Fprintf(a.stderr, "flaketrap: %d of %d failed tests passed when run again\n", passed, len(firstFailed))
	}
	if len(failing) == 0 {
		fmt.Fprintf(a.stderr, "flaketrap: exiting 0 instead of %d\n", code)
		return nil
	}
	if rerr != nil {
		return keep(rerr.Error())
	}
	if *ingest && source == fromServer {
		// With this run, a test may have become BROKEN.
		now, _, err := a.serverRules(ctx, f, m)
		if err != nil {
			a.log.Warn("could not fetch the quarantine list again; using the one from before the upload", "err", err)
		} else {
			maps.DeleteFunc(rules, func(key string, _ muteRule) bool { _, ok := now[key]; return !ok })
		}
	}
	var open []string
	for _, r := range failing {
		switch why := unresolved(r, rules, strict); why {
		case "":
		case "failed":
			open = append(open, r.Key)
		default:
			open = append(open, r.Key+" ("+why+")")
		}
	}
	if len(open) > 0 {
		sort.Strings(open)
		fmt.Fprintf(a.stderr, "flaketrap: %d of %d failing tests are not muted:\n", len(open), len(failing))
		for _, k := range open {
			fmt.Fprintf(a.stderr, "  %s\n", k)
		}
		return exitCode(code)
	}
	fmt.Fprintf(a.stderr, "flaketrap: all %d failing tests are quarantined (%s); exiting 0 instead of %d\n", len(failing), source, code)
	for _, r := range failing {
		fmt.Fprintf(a.stderr, "  muted %s\n", r.Key)
	}
	return nil
}

type testVariant struct{ key, variant string }

func failedTests(results []junit.Result) map[testVariant]bool {
	out := map[testVariant]bool{}
	for _, r := range results {
		if r.Outcome == junit.Failed {
			out[testVariant{r.Key, r.Variant}] = true
		}
	}
	return out
}

// exec runs the command with this process's standard streams and returns
// its exit status. A command that cannot start is an error.
func (a *app) exec(ctx context.Context, argv []string) (int, error) {
	return a.execTo(ctx, argv, a.stdout, a.stderr)
}

func (a *app) execTo(ctx context.Context, argv []string, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	// Test code and its dependencies have no business with these tokens:
	// an ingest token could forge the history that decides quarantine.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, v, _ := strings.Cut(kv, "=")
		// A PostgreSQL URL usually holds a password.
		if strings.EqualFold(k, "FLAKETRAP_DB") && store.Redact(v) != v {
			return true
		}
		return strings.EqualFold(k, "FLAKETRAP_TOKEN") || strings.EqualFold(k, "GH_TOKEN") || strings.EqualFold(k, "GITHUB_TOKEN")
	})
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		if c := ee.ExitCode(); c > 0 {
			return c, nil
		}
		// Killed by a signal: report a failure, never success.
		return 1, nil
	}
	return 0, err
}

// fileState is what changes when a report is written again.
type fileState struct {
	size    int64
	modTime time.Time
}

// snapshot records the reports that exist before the command runs.
func snapshot(glob string) map[string]fileState {
	out := map[string]fileState{}
	all, _ := expand([]string{glob})
	for _, p := range all {
		if info, err := os.Stat(p); err == nil {
			out[p] = fileState{info.Size(), info.ModTime()}
		}
	}
	return out
}

// freshReports parses the reports matching glob that this run created or
// rewrote. A report left unchanged from an earlier run would make the
// decision about the wrong tests.
func (a *app) freshReports(glob string, before map[string]fileState, opt junit.Options, warn bool) ([]string, []junit.Result, int, error) {
	all, err := expand([]string{glob})
	if err != nil {
		return nil, nil, 0, err
	}
	var files []string
	for _, p := range all {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if old, ok := before[p]; ok && old.size == info.Size() && old.modTime.Equal(info.ModTime()) {
			if warn {
				a.log.Warn("ignoring report this run did not write", "file", p)
			}
			continue
		}
		files = append(files, p)
	}
	if len(files) == 0 {
		return nil, nil, 0, fmt.Errorf("no report matching %q was written by this run", glob)
	}
	results, skipped, err := a.parseFiles(files, opt)
	if err != nil {
		return files, nil, skipped, err
	}
	if skipped > 0 {
		// A truncated report could hide a failure that is not quarantined.
		return files, results, skipped, fmt.Errorf("%d of %d reports could not be parsed", skipped, len(files))
	}
	return files, results, skipped, nil
}

// muteRule says which failures of a quarantined test may be ignored.
type muteRule struct {
	all   bool
	known []string
}

func newMuteRule(mode string, known []string) muteRule {
	return muteRule{all: mode != store.ModeMuteKnown, known: known}
}

func (r muteRule) covers(t junit.Result) bool {
	if r.all {
		return true
	}
	fps := junit.Fingerprints(t.FailureFP)
	return len(fps) > 0 && !slices.ContainsFunc(fps, func(fp string) bool { return !slices.Contains(r.known, fp) })
}

const fromServer = "server"

func (a *app) serverRules(ctx context.Context, f *uploadFlags, m uploadMeta) (map[string]muteRule, string, error) {
	entries, err := a.client(*f.server, *f.token).Quarantine(ctx, m.ci.Repo, *f.suite)
	if err != nil {
		return nil, "", err
	}
	rules := map[string]muteRule{}
	for _, e := range entries {
		if e.Muted() && (e.ExpiresAt.IsZero() || e.ExpiresAt.After(a.now())) {
			rules[e.Key] = newMuteRule(e.Mode, e.KnownFailures)
		}
	}
	return rules, fromServer, nil
}

var errNoList = errors.New("no quarantine list")

// muteRules returns the rules by test key, and where they came from.
func (a *app) muteRules(ctx context.Context, f *uploadFlags, m uploadMeta, qfile string) (map[string]muteRule, string, error) {
	if *f.server != "" {
		rules, source, err := a.serverRules(ctx, f, m)
		if err == nil {
			return rules, source, nil
		}
		a.log.Warn("could not fetch the quarantine list; trying the committed file", "err", err)
	}
	qf, err := quarantine.ReadFile(qfile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("%w: no reachable server and no %s", errNoList, qfile)
	}
	if err != nil {
		return nil, "", err
	}
	if qf.Suite != "" && qf.Suite != *f.suite {
		return nil, "", fmt.Errorf("%s is for suite %q, not %q", qfile, qf.Suite, *f.suite)
	}
	rules := map[string]muteRule{}
	for _, e := range qf.Tests {
		if e.Active(a.now()) {
			rules[e.Key] = newMuteRule(e.Mode, e.Known)
		}
	}
	return rules, qfile, nil
}
