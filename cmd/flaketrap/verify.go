package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
)

func (a *app) verify(ctx context.Context, args []string) error {
	fs := a.newFlagSet("verify", `verify -junit GLOB [flags] -- COMMAND [ARGS...]

Runs tests many times to check that a flaky test is fixed. It exits 0 when
every run passes, and otherwise shows how often the test failed and why.

With -test and -format, the arguments that select this one test are added
to the end of COMMAND. Without them, COMMAND runs as it is and every test in
its reports counts. For example:

  flaketrap verify -test 'example.com/api/store::TestLock' -format go \
    -junit 'reports/*.xml' -- gotestsum --junitfile reports/unit.xml --

Nothing is stored or uploaded. The output of COMMAND is shown only when it
does not work at all.`)
	var (
		junitGlob     = fs.String("junit", "", "`glob` of the JUnit reports the command writes (required)")
		key           = fs.String("test", "", "`key` of the test, as shown in reports and the web UI")
		format        = fs.String("format", "", "test `runner` to select -test for: "+strings.Join(quarantine.SelectFormats, ", "))
		times         = fs.Int("times", 50, "`number` of runs")
		failFast      = fs.Bool("fail-fast", false, "stop at the first failure")
		strip, redact listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	opt, err := parseOptions(strip, redact)
	if err != nil {
		return err
	}
	argv := fs.Args()
	switch {
	case *junitGlob == "":
		return usagef("verify: -junit is required")
	case len(argv) == 0:
		return usagef("verify: no command given; put it after --")
	case *times < 1:
		return usagef("verify: -times must be at least 1")
	case (*key == "") != (*format == ""):
		return usagef("verify: -test and -format go together")
	}
	if *key != "" {
		if !slices.Contains(quarantine.SelectFormats, *format) {
			return usagef("verify: -format must be one of %s", strings.Join(quarantine.SelectFormats, ", "))
		}
		t, ok := testFromKey(*key)
		if !ok {
			return usagef("verify: %q is not a test key; copy it from flaketrap report or the web UI", *key)
		}
		sel, left, err := quarantine.Select(*format, []junit.Result{t})
		if err != nil {
			return fmt.Errorf("verify: %w", err)
		}
		if len(left) > 0 {
			return fmt.Errorf("verify: %s cannot run %s on its own; leave out -test and -format, and select it in the command", *format, *key)
		}
		argv = append(argv, sel...)
	}

	var (
		done, failed int
		errs         = map[string]*seenError{}
	)
	for done < *times {
		why, out, err := a.verifyOnce(ctx, argv, *junitGlob, *key, opt)
		if ctx.Err() != nil {
			break
		}
		if err != nil && done == 0 {
			// Not a flaky test but a wrong command.
			_, _ = a.stderr.Write(out)
			return fmt.Errorf("verify: %w", err)
		}
		if err != nil {
			why = []junit.Result{{Message: err.Error(), FailureFP: err.Error()}}
		}
		done++
		if len(why) == 0 {
			fmt.Fprint(a.stderr, ".")
			continue
		}
		failed++
		fmt.Fprint(a.stderr, "F")
		for _, r := range why {
			id := r.Key + "\n" + r.FailureFP
			if errs[id] == nil {
				errs[id] = &seenError{result: r}
			}
			errs[id].runs++
		}
		if *failFast {
			break
		}
	}
	fmt.Fprintln(a.stderr)

	name := cmp.Or(*key, "The command")
	if failed > 0 {
		fmt.Fprintf(a.stdout, "%s failed in %d of %d runs (%.0f%%).\n", name, failed, done, max(1, 100*float64(failed)/float64(done)))
		for _, e := range slices.SortedFunc(maps.Values(errs), func(x, y *seenError) int {
			return cmp.Or(cmp.Compare(y.runs, x.runs), cmp.Compare(x.result.Key, y.result.Key), cmp.Compare(x.result.Message, y.result.Message))
		}) {
			fmt.Fprintf(a.stdout, "\n%d x %s\n", e.runs, cmp.Or(e.result.Key, "no result"))
			for line := range strings.Lines(e.result.Message) {
				fmt.Fprintf(a.stdout, "    %s\n", strings.TrimRight(line, "\r\n"))
			}
		}
		return exitCode(exitError)
	}
	if done < *times {
		fmt.Fprintf(a.stdout, "Stopped after %d of %d runs, none of which failed.\n", done, *times)
		return exitCode(exitError)
	}
	fmt.Fprintf(a.stdout, "%s passed in all %d runs.\n", name, done)
	if n := wouldHaveFailed(done); n > 1 {
		fmt.Fprintf(a.stdout, "If it still failed 1 time in %d or more often, it would have failed here with 95%% certainty.\n", n)
	}
	return nil
}

type seenError struct {
	result junit.Result
	runs   int
}

// wouldHaveFailed returns the largest n for which a test that fails 1 time
// in n fails at least once in the given number of runs, with 95% certainty.
func wouldHaveFailed(runs int) int {
	return int(1 / (1 - math.Pow(0.05, 1/float64(runs))))
}

// verifyOnce runs the command once and returns the failures of the test, or
// of all tests without a key. An error means that the test gave no result.
func (a *app) verifyOnce(ctx context.Context, argv []string, glob, key string, opt junit.Options) (why []junit.Result, out []byte, err error) {
	var buf bytes.Buffer
	before := snapshot(glob)
	code, err := a.execTo(ctx, argv, &buf, &buf)
	if err != nil {
		return nil, buf.Bytes(), err
	}
	_, results, _, err := a.freshReports(glob, before, opt, false)
	if err != nil {
		return nil, buf.Bytes(), err
	}
	ran, anyFailed := false, false
	for _, r := range results {
		// A runner that retries by itself must not hide a failure here.
		bad := r.FailedAttempts > 0
		anyFailed = anyFailed || bad
		if r.Outcome == junit.Skipped || key != "" && !hasKey(r, key) {
			continue
		}
		ran = true
		if bad {
			why = append(why, r)
		}
	}
	switch {
	case !ran && key != "":
		return nil, buf.Bytes(), fmt.Errorf("the reports have no result for %s", key)
	case !ran:
		return nil, buf.Bytes(), fmt.Errorf("the reports have no test that ran")
	case code != 0 && !anyFailed:
		return nil, buf.Bytes(), fmt.Errorf("the command failed with status %d but no test did", code)
	}
	return why, buf.Bytes(), nil
}

// hasKey compares without looking at the rest of the report: a key has the
// file in it only when another test in the same report has the same name.
func hasKey(r junit.Result, key string) bool {
	return key == r.Key || key == identity.Key(r.Classname, r.Name, "") || key == identity.Key(r.Classname, r.Name, r.File)
}

var (
	keyFile    = regexp.MustCompile(`^(.*) \(([^()\s]+\.[^()\s]+)\)$`)
	sourceFile = regexp.MustCompile(`^\.[cm]?[jt]sx?$`)
)

// testFromKey is the reverse of identity.Key, as far as selecting the test
// needs it.
func testFromKey(key string) (junit.Result, bool) {
	class, name, ok := strings.Cut(key, "::")
	if !ok || name == "" {
		return junit.Result{}, false
	}
	t := junit.Result{Classname: class, Name: name}
	if sourceFile.MatchString(path.Ext(class)) {
		t.File = class
	}
	if m := keyFile.FindStringSubmatch(name); m != nil && strings.Contains(m[2], "/") {
		t.Name, t.File = m[1], m[2]
	}
	return t, true
}
