// Package repro writes the commands that make a flaky test fail again on a
// developer's machine.
package repro

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	certainty = 0.95
	minRuns   = 10
	maxRuns   = 1000
	// recent is how many results count, so that every caller gives one answer.
	recent = 100
)

// Plan says how to make a test fail again.
type Plan struct {
	// SHA is the commit of the newest failure and Variant where it happened.
	SHA     string `json:"sha,omitempty"`
	Variant string `json:"variant,omitempty"`
	// Checkout is the command that gets that commit.
	Checkout string `json:"checkout,omitempty"`
	// Failed of Attempts attempts failed recently in this variant.
	Failed   int `json:"failed_attempts"`
	Attempts int `json:"attempts"`
	// Runs is how often to run the test, and Certainty the chance in percent
	// that it then fails at least once, if it fails as often as in CI.
	Runs      int `json:"runs"`
	Certainty int `json:"certainty_percent"`
	// TestTimeMS is about how long the test itself takes for all runs.
	TestTimeMS int64     `json:"test_time_ms,omitempty"`
	Commands   []Command `json:"commands"`
}

// TestTime is TestTimeMS as text, or "" if it is less than a minute.
func (p Plan) TestTime() string {
	d := time.Duration(p.TestTimeMS) * time.Millisecond
	switch {
	case d < time.Minute:
		return ""
	case d < 100*time.Minute:
		return fmt.Sprintf("%.0f min", d.Minutes())
	}
	return fmt.Sprintf("%.0f h", d.Hours())
}

// Command runs the test until it fails, for a POSIX shell.
type Command struct {
	Runner  string `json:"runner"`
	Command string `json:"command"`
}

// For returns nil when the test did not fail recently, when its runner is not
// known, or when no safe command can select it.
func For(d store.TestDetail) *Plan {
	history := d.History[:min(len(d.History), recent)]
	last := slices.IndexFunc(history, func(h store.HistoryEntry) bool { return h.FailedAttempts > 0 })
	if last < 0 || len(d.Runners) == 0 || !safe(d.Classname, d.Name, d.File) {
		return nil
	}
	p := &Plan{Variant: history[last].Variant}
	// An import adds the CI run to the commit of a pull request.
	p.SHA, _, _ = strings.Cut(history[last].SHA, "-run")
	var ms, ran int64
	for _, h := range history {
		if h.Variant != p.Variant || h.Attempts == 0 || h.Outcome == string(junit.Skipped) {
			continue
		}
		p.Failed += h.FailedAttempts
		p.Attempts += h.Attempts
		ms += h.DurationMS
		ran++
	}
	if p.Attempts == 0 {
		return nil
	}
	p.Runs, p.Certainty = runs(float64(p.Failed) / float64(p.Attempts))
	p.TestTimeMS = ms / ran * int64(p.Runs)
	if commit.MatchString(p.SHA) {
		p.Checkout = "git fetch origin " + p.SHA + " && git switch --detach " + p.SHA
	}
	t := junit.Result{Classname: d.Classname, Name: d.Name, File: d.File}
	for _, runner := range d.Runners {
		if len(d.Runners) > 1 && !fits(runner, t) {
			continue
		}
		args, left, err := quarantine.Select(runner, []junit.Result{t})
		if err != nil || len(left) > 0 {
			continue
		}
		p.Commands = append(p.Commands, Command{Runner: runner, Command: command(runner, args, t, p)})
	}
	if len(p.Commands) == 0 {
		return nil
	}
	return p
}

// A fetch by an abbreviated ID does not work.
var commit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// safe refuses what a test name from a report could use to hide something in
// a command that a person copies, or to be read as an option.
func safe(classname, name, file string) bool {
	for _, s := range []string{classname, name, file} {
		if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return false
		}
	}
	for _, s := range []string{classname, file} {
		if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "@") {
			return false
		}
	}
	return true
}

// runs returns how many runs show a failure with 95% certainty, and the
// certainty that is left within the limits.
func runs(rate float64) (n, percent int) {
	if rate >= 1 {
		return minRuns, 100
	}
	want := math.Ceil(math.Log(1-certainty) / math.Log1p(-rate))
	n = int(min(max(want, minRuns), maxRuns))
	return n, int(100 * (1 - math.Pow(1-rate, float64(n))))
}

var sourceExt = map[string]string{
	"pytest":     `\.py$`,
	"rspec":      `\.rb$`,
	"cypress":    `\.[cm]?[jt]sx?$`,
	"playwright": `\.[cm]?[jt]sx?$`,
	"vitest":     `\.[cm]?[jt]sx?$`,
}

// fits reports whether a test of an upload with reports of several runners
// can come from this one.
func fits(runner string, t junit.Result) bool {
	ext, ok := sourceExt[runner]
	switch {
	case ok && t.File != "":
		return regexp.MustCompile(ext).MatchString(t.File)
	case runner == "playwright", runner == "vitest":
		return regexp.MustCompile(ext).MatchString(t.Classname)
	case runner == "go":
		return t.File == "" && goPackage.MatchString(t.Classname)
	case runner == "surefire", runner == "gradle", runner == "dotnet":
		return t.File == "" && dotted.MatchString(t.Classname)
	}
	return !ok
}

var (
	goPackage = regexp.MustCompile(`^[\w.~-]+(/[\w.~-]+)+$`)
	dotted    = regexp.MustCompile(`^[\pL_][\pL\pN_$+]*(\.[\pL_][\pL\pN_$+]*)+$`)
)

func command(runner string, args []string, t junit.Result, p *Plan) string {
	repeat := true
	var prefix string
	switch runner {
	case "go":
		repeat = false
		prefix = "go test -failfast"
		args[slices.Index(args, "-count=1")] = fmt.Sprintf("-count=%d", p.Runs)
		// go test gives up after 10 minutes, which looks like a failure.
		if m := int(p.TestTimeMS/60_000) * 3; m > 10 {
			prefix += fmt.Sprintf(" -timeout=%dm", m)
		}
	case "playwright":
		repeat = false
		prefix = fmt.Sprintf("npx playwright test -x --retries=0 --repeat-each=%d", p.Runs)
	case "pytest":
		prefix = "pytest"
	case "jest":
		prefix = "npx jest"
		if t.File != "" {
			args = append(args, "--runTestsByPath", t.File)
		}
	case "vitest":
		prefix = "npx vitest run --retry=0"
	case "surefire":
		// Modules without the test would fail, before those that have it.
		prefix = "mvn test -Dsurefire.rerunFailingTestsCount=0 -Dsurefire.failIfNoSpecifiedTests=false"
	case "gradle":
		prefix = "./gradlew test"
	case "dotnet":
		prefix = "dotnet test"
	case "rspec":
		prefix = "bundle exec rspec"
	case "cypress":
		prefix = "npx cypress run --config retries=0"
	}
	line := cmp.Or(prefix, runner)
	for _, a := range args {
		line += " " + quote(a)
	}
	if !repeat {
		return line
	}
	return fmt.Sprintf("for i in $(seq %d); do %s || break; done", p.Runs, line)
}

var plain = regexp.MustCompile(`^[\w./:=,-]+$`)

func quote(s string) string {
	if plain.MatchString(s) {
		return s
	}
	return quarantine.ShellQuote(s)
}
