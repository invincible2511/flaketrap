// Package setup finds the step of a CI workflow that runs the tests and puts
// flaketrap around it.
package setup

import (
	"maps"
	"regexp"
	"strings"
)

// report is where the commands that this package changes write to.
const (
	reportFile = "reports/unit.xml"
	reportGlob = "reports/*.xml"
)

// Plan is how to run a test command so that it writes JUnit reports.
type Plan struct {
	// Runner is a name of quarantine.SelectFormats.
	Runner string
	// Command is the test command, changed to write reports.
	Command string
	// JUnit is the pattern of the reports.
	JUnit string
	// Upload is set for build tools that write reports anyway. Tests are only a
	// part of what they do, and they stop when a test fails. So their step stays
	// as it is, and another one after it uploads the reports.
	Upload bool
	// Todo is what a person has to do in the project first.
	Todo string
	// Why says why there is no Command, if there is more to say than that the
	// tests are a part of something longer.
	Why string
}

type rule struct {
	runner string
	match  *regexp.Regexp
	// not matches the calls of the runner that run no tests.
	not *regexp.Regexp
	// add is what makes the command write a report, unless has matches.
	add string
	has *regexp.Regexp
	// early is for options like those of the variable early that mean something
	// else to other runners.
	early *regexp.Regexp
	// change does the same for a command that needs more than that.
	change func(string) string
	junit  string
	todo   string
	upload bool
}

const (
	// js is how a program of a Node.js project is started.
	js    = `^(?:npx (?:--no-install |--yes |-y )?|yarn (?:run )?|pnpm (?:exec )?|bunx )?`
	pages = "https://invincible2511.github.io/flaketrap/runners/"

	goRun = "go run gotest.tools/gotestsum@v1.13.0"
	// With go run, an older Go would switch to the version that gotestsum needs,
	// and test with that one too. Installed on its own, for the machine it runs
	// on, it takes the Go that the workflow set up.
	goInstall = `GOBIN="$RUNNER_TEMP" GOTOOLCHAIN=auto GOFLAGS= GOOS= GOARCH= go install gotest.tools/gotestsum@v1.13.0`
	goBinary  = `"$RUNNER_TEMP/gotestsum"`
)

var rules = []rule{
	{runner: "go", match: regexp.MustCompile(`^go test(?: |$)`), junit: reportGlob,
		not: regexp.MustCompile(` -(?:c|bench|fuzz|list|run[= ]\^\$)(?:[= ]|$)`),
		change: func(c string) string {
			return goRun + " --junitfile " + reportFile + " --" + strings.TrimPrefix(c, "go test")
		}},
	{runner: "go", match: regexp.MustCompile(`^(?:gotestsum|go run gotest\.tools/gotestsum@\S+)(?: |$)`), junit: reportGlob,
		has: regexp.MustCompile(` --junitfile[= ](\S+)`),
		change: func(c string) string {
			return regexp.MustCompile(`^(?:gotestsum|go run \S+)`).ReplaceAllString(c, "$0 --junitfile "+reportFile)
		}},
	{runner: "pytest", match: regexp.MustCompile(`^(?:(?:poetry|uv|pipenv|hatch|pdm|rye) run |python3? -m |coverage run (?:\S+ )*-m )*(?:pytest|py\.test)(?: |$)`),
		not:   regexp.MustCompile(` --(?:co|collect-only|fixtures)(?: |$)`),
		early: regexp.MustCompile(` -[a-zA-Z]*x[a-zA-Z]*(?: |$)`),
		has:   regexp.MustCompile(` --junit-?xml[= ](\S+)`), add: " --junitxml=" + reportFile, junit: reportGlob},
	{runner: "vitest", match: regexp.MustCompile(js + `vitest(?: |$)`),
		not:   regexp.MustCompile(` (?:bench|list|init)(?: |$)`),
		add:   " --reporter=default --reporter=junit --outputFile.junit=" + reportFile,
		junit: reportGlob},
	{runner: "jest", match: regexp.MustCompile(js + `jest(?: |$)`),
		not:   regexp.MustCompile(` --(?:listTests|clearCache|showConfig|init)(?: |$)`),
		add:   " --reporters=default --reporters=jest-junit",
		junit: reportGlob,
		todo:  "Jest needs the package jest-junit and its settings in package.json: " + pages + "jest/"},
	{runner: "playwright", match: regexp.MustCompile(js + `playwright test(?: |$)`), junit: reportGlob,
		not:   regexp.MustCompile(` --list(?: |$)`),
		early: regexp.MustCompile(` -x(?: |$)`),
		todo:  "Playwright needs the junit reporter in playwright.config: " + pages + "playwright/"},
	{runner: "cypress", match: regexp.MustCompile(js + `cypress run(?: |$)`), junit: "results/*.xml",
		todo: "Cypress needs the package mocha-junit-reporter and its settings in cypress.config: " + pages + "cypress/"},
	{runner: "rspec", match: regexp.MustCompile(`^(?:bundle exec )?rspec(?: |$)`),
		add:   " --format progress --format RspecJunitFormatter --out " + reportFile,
		junit: reportGlob,
		todo:  "RSpec needs the gem rspec_junit_formatter in the Gemfile: " + pages + "rspec/"},
	{runner: "dotnet", match: regexp.MustCompile(`^dotnet test(?: |$)`),
		add:   ` --logger "junit;LogFilePath=$PWD/reports/{assembly}.xml;MethodFormat=Class"`,
		junit: reportGlob,
		todo:  ".NET needs the package JunitXml.TestLogger in the test projects: " + pages + "dotnet/"},
	{runner: "surefire", match: regexp.MustCompile(`^(?:\./mvnw|mvn|mvnd)(?: \S+)* (?:test|package|verify|install|deploy)(?: |$)`),
		not:   regexp.MustCompile(` -D(?:skipTests|maven\.test\.skip)(?:=true)?(?: |$)`),
		junit: "**/target/surefire-reports/TEST-*.xml", upload: true},
	{runner: "gradle", match: regexp.MustCompile(`^(?:\./gradlew|gradle)(?: \S+)* (?:\S+:)?(?:test|check|build)(?: |$)`),
		not:   regexp.MustCompile(` (?:-x|--exclude-task) (?:\S+:)?(?:test|check)(?: |$)`),
		junit: "**/build/test-results/**/TEST-*.xml", upload: true},
}

// early matches options that end the tests at the first failure, or that fail
// for another reason than a test. If the only failed test is muted, nobody
// would see that the others did not run, or that the coverage is too low.
var early = regexp.MustCompile(` (?:--?failfast|--fail-fast|--exitfirst|--maxfail|--stepwise|--sw|--bail|-b|--max-failures|--auto-cancel-after-failures|` +
	`--cov-fail-under|--coverage[.-]?[tT]hresholds?\S*|[-/]p:Threshold\w*)(?:[= ]|$)`)

const whyEarly = "it stops at the first failure or has a limit for the coverage, and a muted failure would hide that"

// special are characters with a meaning to the shell that the rules do not
// understand. After a pipe or a second command an added option would go to the
// wrong program, and the exit status can be that of another one.
const special = "|&;<>`\\#"

var (
	// script is a call of a script in package.json. "bun test" is not one.
	script    = regexp.MustCompile(`^(?:(npm) (?:run |run-script )|(npm) |(?:yarn|pnpm) (?:run )?|bun run )([\w:.-]+)( .*)?$`)
	env       = regexp.MustCompile(`^(?:[A-Za-z_]\w*=[\w./:=-]* +)+`)
	separator = regexp.MustCompile(`[|&;]+`)
	// maybe is a program that can start the tests, with any runner.
	maybe      = regexp.MustCompile(`^(?:uv run (?:\S+ )*)?(?:(?:make|just|task|rake|bundle exec rake|cargo|bazel|npm run|yarn|pnpm|bun|composer) (?:\S+ )*(?:\S*test|ci$|check$)|tox\b|nox\b|mocha\b|ctest\b|(?:bash |sh )?(?:\./)?(?:vendor/bin/phpunit|scripts?/\S*(?:test|ci\b|cibuild))|npm test)`)
	expression = regexp.MustCompile(`\$\{\{.*?\}\}`)
	info       = regexp.MustCompile(` --(?:help|version)(?: |$)`)
)

// ForCommand returns how to run one line of a shell script, and whether it
// runs tests. If it does but cannot be changed safely, the plan has no
// Command. scripts are those of package.json.
func ForCommand(line string, scripts map[string]string) (p Plan, tests bool) {
	line = strings.TrimSpace(line)
	if vars := env.FindString(line); vars != "" {
		p, tests = ForCommand(line[len(vars):], scripts)
		if p.Command != "" {
			p.Command = vars + p.Command
		}
		return p, tests
	}
	if m := script.FindStringSubmatch(line); m != nil && scripts[m[3]] != "" && (m[2] == "" || m[3] == "test") {
		p, tests := forScript(line, m[1]+m[2] != "", m[4], strings.TrimSpace(scripts[m[3]]), without(scripts, m[3]))
		if tests && !p.Upload && early.MatchString(m[4]) {
			p.Command, p.Why = "", whyEarly
		}
		if scripts["post"+m[3]] != "" {
			// It would not run after a failure that is muted.
			p.Command = ""
		}
		return p, tests
	}
	first := line
	masked := expression.ReplaceAllStringFunc(line, func(e string) string { return strings.Repeat("x", len(e)) })
	if i := strings.IndexAny(masked, special); i >= 0 {
		first = strings.TrimSpace(line[:i])
	}
	for _, r := range rules {
		if !r.match.MatchString(first) || info.MatchString(first) || r.not != nil && r.not.MatchString(first) {
			continue
		}
		p := Plan{Runner: r.runner, Command: line, JUnit: r.junit, Todo: r.todo, Upload: r.upload}
		if p.Upload {
			return p, true
		}
		if early.MatchString(first) || r.early != nil && r.early.MatchString(first) {
			p.Command, p.Why = "", whyEarly
			return p, true
		}
		if first != line {
			p.Command = ""
			return p, true
		}
		if r.has != nil {
			if m := r.has.FindStringSubmatch(first); m != nil {
				p.JUnit = strings.Trim(m[1], `"'`)
				if strings.ContainsAny(p.JUnit, "$") {
					p.Command = ""
				}
				return p, true
			}
		}
		switch {
		case r.add == "" && r.change == nil || strings.Contains(first, "=jest-junit"):
		case r.change != nil:
			p.Command = r.change(line)
		case strings.Contains(line, " -- "):
			// What follows is not read as an option.
			p.Command = ""
		default:
			p.Command += r.add
		}
		return p, true
	}
	if first != line && first != "" {
		for _, part := range separator.Split(line, -1)[1:] {
			if p, ok := ForCommand(part, scripts); ok {
				if !p.Upload {
					p.Command = ""
				}
				return p, true
			}
		}
	}
	return Plan{}, false
}

// forScript is ForCommand for a call of a script in package.json with the
// text inner.
func forScript(line string, npm bool, args, inner string, scripts map[string]string) (Plan, bool) {
	p, ok := ForCommand(inner, scripts)
	if !ok || p.Command == "" || p.Upload {
		return p, ok
	}
	added, ok := strings.CutPrefix(p.Command, inner)
	switch {
	case !ok || strings.ContainsAny(args, special):
		// The change is inside the script, where a workflow cannot make it.
		p.Command = ""
		return p, true
	case added != "" && npm && !strings.Contains(args+" ", " -- "):
		added = " --" + added
	}
	p.Command = line + added
	return p, true
}

func without(scripts map[string]string, name string) map[string]string {
	rest := maps.Clone(scripts)
	delete(rest, name)
	return rest
}
