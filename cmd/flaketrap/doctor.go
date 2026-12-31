package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/ci"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

// checkup prints what the doctor finds, in sections.
type checkup struct {
	*app
	title    string
	problems int
}

func (c *checkup) section(title string) { c.title = title }

func (c *checkup) line(mark, format string, args ...any) {
	if c.title != "" {
		fmt.Fprintf(c.stdout, "\n%s\n", c.title)
		c.title = ""
	}
	fmt.Fprintf(c.stdout, "  %-8s %s\n", mark, fmt.Sprintf(format, args...))
}

func (c *checkup) ok(format string, args ...any)   { c.line("ok", format, args...) }
func (c *checkup) note(format string, args ...any) { c.line("note", format, args...) }

// problem prints what is wrong and how to fix it.
func (c *checkup) problem(what, fix string) {
	c.problems++
	c.line("PROBLEM", "%s", what)
	for l := range strings.Lines(fix) {
		fmt.Fprintf(c.stdout, "           %s\n", strings.TrimRight(l, "\n"))
	}
}

func (a *app) doctor(ctx context.Context, args []string) error {
	fs := a.newFlagSet("doctor", `doctor [flags] [REPORT|DIR|GLOB...]

Finds out why flaketrap does not work as expected: checks the server, the
token, what CI tells about the commit, the uploads of the last 14 days, and
the JUnit reports that you name. Says for each problem how to fix it. It changes
nothing, and exits 1 if there is a problem.

Run it where the problem is: in the CI job, or in your clone with the same
flags or environment variables.`)
	var (
		db        = a.dbFlag(fs, "; ignored with -server")
		srv       = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` (env FLAKETRAP_SERVER)")
		tok       = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		repo      = fs.String("repo", "", "repository `owner/name` (default from CI or the git remote)")
		qfile     = fs.String("quarantine", quarantine.DefaultPath, "committed quarantine `file` to check, if it exists")
		protected = fs.String("protected", "main,master", "without -server: comma-separated protected branch `patterns`")
		strip     listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	opt, err := parseOptions(strip, nil)
	if err != nil {
		return err
	}
	c := &checkup{app: a}
	fmt.Fprintf(a.stdout, "flaketrap %s\n", buildVersion())
	name := c.checkCI(ctx, *repo)
	if *srv != "" {
		c.checkServer(ctx, *srv, a.tokenOr(*tok), name)
	} else {
		c.checkDatabase(ctx, *db, name, store.ProtectedBranches(splitList(*protected)))
	}
	if fs.NArg() > 0 {
		c.checkReports(fs.Args(), opt)
	}
	c.checkQuarantineFile(*qfile)

	fmt.Fprintln(a.stdout)
	if c.problems > 0 {
		fmt.Fprintf(a.stdout, "Found %s.\n", plural(c.problems, "problem"))
		return exitCode(1)
	}
	fmt.Fprintln(a.stdout, "No problems found.")
	if fs.NArg() == 0 {
		fmt.Fprintln(a.stdout, "To check your reports too, name them: flaketrap doctor 'reports/*.xml'")
	}
	return nil
}

// checkCI checks what the environment tells about the run, and returns the
// repository.
func (c *checkup) checkCI(ctx context.Context, repo string) string {
	m := ci.FromEnv(c.getenv)
	if m == (ci.Meta{}) {
		if repo == "" {
			if remote, err := git(ctx, "config", "--get", "remote.origin.url"); err == nil {
				_, repo = splitRemote(remote)
			}
		}
		c.section("This computer")
		if repo == "" {
			c.note("not a git clone with a remote; use -repo owner/name to check the uploads of a repository")
		} else {
			c.ok("repository %s", repo)
		}
		if c.getenv("CI") != "" {
			c.note("this CI is not one that flaketrap knows, so give -repo, -sha, -branch, -pr, -run-id and -job to the command that uploads")
		}
		return repo
	}
	c.section("This CI job")
	repo = firstOf(repo, m.Repo)
	if repo == "" {
		c.problem("CI does not name the repository.", "Add -repo owner/name to the command that uploads.")
	} else {
		c.ok("repository %s", repo)
	}
	if m.SHA == "" {
		c.problem("CI does not name the commit, so flaketrap cannot see that the same code failed and passed.",
			`Add -sha "$(git rev-parse HEAD)" to the command that uploads.`)
	} else {
		c.ok("commit %.10s", m.SHA)
	}
	switch {
	case m.PR != 0:
		c.ok("pull request %d, branch %s", m.PR, m.Branch)
	case m.Branch == "":
		c.problem("CI does not name the branch, so failures on your main branch do not count as such.", "Add -branch to the command that uploads.")
	default:
		c.ok("branch %s", m.Branch)
	}
	return repo
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// maxSkew is how far the clocks may be apart.
const maxSkew = 5 * time.Minute

func (c *checkup) checkServer(ctx context.Context, server, token, repo string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		c.section("Server")
		c.problem("The server address is not a URL.", "Use the full address, for example https://flaketrap.example.com")
		return
	}
	c.section("Server " + u.Redacted())
	if token == "" {
		c.problem("There is no token.", tokenFix(c.getenv))
		return
	}
	client := c.client(server, token)
	setup, err := client.Setup(ctx, repo)
	var se *api.StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusUnauthorized:
		c.problem("The server does not accept the token. It is wrong, revoked, or from another server.",
			"Create a new one on the server: flaketrap token create -scope ingest -repo "+firstOf(repo, "owner/name"))
		return
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		c.oldServer(ctx, client, repo)
		return
	case errors.As(err, &se):
		c.problem(fmt.Sprintf("The server answered %d: %.200s", se.Code, firstLine(se.Message)), "Look at the log of the server, and at the proxy in front of it.")
		return
	case err != nil:
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		c.problem(fmt.Sprintf("No connection: %v", err),
			"Check that the server runs and that this machine can reach it: "+strings.TrimRight(u.Redacted(), "/")+"/healthz must answer \"ok\".\nInside a container, localhost is the container itself.")
		return
	}
	c.ok("reachable, version %s", setup.Version)
	if v := buildVersion(); v != setup.Version && v != "dev" && setup.Version != "dev" {
		c.note("this command has version %s; use the same as the server", v)
	}
	if d := c.now().Sub(setup.Time); d.Abs() > maxSkew {
		c.problem(fmt.Sprintf("The clocks of this machine and the server are %s apart, so runs get the wrong order.", d.Abs().Round(time.Minute)),
			"Turn on time synchronization on both.")
	}
	switch setup.Scope {
	case store.ScopeIngest:
		if repo != "" && repo != setup.TokenRepo {
			c.problem(fmt.Sprintf("The token is for the repository %s, but this one is %s.", setup.TokenRepo, repo),
				"The names must be exactly the same, with upper and lower case. Create a token for this repository on the server:\nflaketrap token create -scope ingest -repo "+repo)
			return
		}
		c.ok("ingest token for %s: may upload", setup.TokenRepo)
	case store.ScopeRead:
		c.ok("read token: may read everything")
		c.note("it may not upload; CI needs an ingest token")
	default:
		c.ok("%s token", setup.Scope)
		if ci.FromEnv(c.getenv) != (ci.Meta{}) {
			c.note("an admin token may change everything; CI only needs an ingest token")
		}
	}
	if repo != "" {
		c.checkUploads(repo, setup.Suites, "start the server with")
	}
}

// oldServer checks a server that does not know the setup request yet.
func (c *checkup) oldServer(ctx context.Context, client *api.Client, repo string) {
	_, err := client.Quarantine(ctx, repo, "")
	var se *api.StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusForbidden:
		c.problem("The token may not be used for "+repo+".", firstLine(se.Message))
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		c.problem("This is not a flaketrap server.", "Check the address. It must not have a path, unless your proxy adds one.")
	case err != nil:
		c.problem(err.Error(), "Look at the log of the server.")
	default:
		c.ok("reachable, and it accepts the token")
		c.note("the server is older than v0.0.7, so its uploads cannot be checked; upgrade it")
	}
}

func tokenFix(getenv func(string) string) string {
	fix := "Set FLAKETRAP_TOKEN to an ingest token of the server."
	switch {
	case getenv("GITHUB_ACTIONS") == "true":
		fix += "\nSecrets are empty in pull requests from forks and from Dependabot. That is normal, and flaketrap then uses the committed quarantine file."
	case getenv("GITLAB_CI") == "true":
		fix += "\nA protected variable is empty on branches that are not protected."
	}
	return fix
}

func (c *checkup) checkDatabase(ctx context.Context, db, repo string, protected store.Protected) {
	c.section("Local database " + store.Redact(db))
	if !strings.Contains(db, "://") {
		if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
			c.note("it does not exist yet; \"flaketrap ingest\" or \"flaketrap import github\" creates it")
			c.note("to check a server, use -server or FLAKETRAP_SERVER")
			return
		}
	}
	st, err := store.Open(ctx, db)
	if err != nil {
		c.problem(err.Error(), "Check -db or FLAKETRAP_DB.")
		return
	}
	defer st.Close()
	since := c.now().UTC().Add(-score.DefaultConfig().Window)
	suites, err := st.Health(ctx, repo, since, protected)
	if err == nil && len(suites) == 0 && repo != "" {
		// Uploads from this computer have no repository unless -repo was given.
		if suites, err = st.Health(ctx, "", since, protected); len(suites) > 0 {
			repo = ""
		}
	}
	if err != nil {
		c.problem(err.Error(), "Check that no other program changed the file.")
		return
	}
	c.checkUploads(repo, suites, "use")
}

// checkUploads looks for the reasons why flaky tests are not found.
func (c *checkup) checkUploads(repo string, suites []store.SuiteHealth, setProtected string) {
	title := "Uploads of the last 14 days"
	if repo != "" {
		title += " for " + repo
	}
	c.section(title)
	if len(suites) == 0 {
		c.problem("There are none.",
			"Send the results of a build with the flaketrap action, \"flaketrap run -ingest\" or \"flaketrap ingest\", or get those of past builds with \"flaketrap import github\".\nIf CI did upload, look at its log, and check that it uses the same repository name.")
		return
	}
	cfg := score.DefaultConfig()
	for _, s := range suites {
		c.ok("suite %s: %s, the last %s", s.Suite, plural(s.Runs, "upload"), ago(c.now().Sub(s.Last)))
		if s.NoCommit > 0 {
			c.problem(fmt.Sprintf("%d of them do not name the commit. That a test failed and passed on the same code cannot be seen there.", s.NoCommit),
				`Add -sha "$(git rev-parse HEAD)" to the command that uploads.`)
		}
		if s.Runs >= cfg.MinRuns && s.Protected == 0 && len(s.Branches) > 0 {
			c.problem("None of them is from a protected branch, so BROKEN tests are not found, and flaky ones later. Branches: "+strings.Join(s.Branches, ", "),
				fmt.Sprintf("If one of these is your main branch, %s -protected %s", setProtected, s.Branches[0]))
		}
		if s.MassFailures*2 > s.Runs {
			c.problem(fmt.Sprintf("In %d of them at least 80%% of the tests failed. flaketrap takes that for a broken environment and does not score it.", s.MassFailures),
				"Look at one of these builds. Often a database or another service is missing.")
		}
		// New tests are normal, so only many of them are a sign.
		if s.Runs >= cfg.MinRuns && s.Once >= 10 && s.Once*5 > s.Tests {
			c.problem(fmt.Sprintf("%d of %d tests were in one upload only. Their names probably change in each run: %s", s.Once, s.Tests, strings.Join(s.OnceNames, ", ")),
				"Take random values, times and addresses out of the names, or remove them with -strip.\nSee https://invincible2511.github.io/flaketrap/help/troubleshooting/")
		}
		if s.Runs < cfg.MinRuns {
			c.note("a test needs %d runs before flaketrap calls it FLAKY or HEALTHY", cfg.MinRuns)
		}
	}
}

func ago(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "just now"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// hidesRetries names the runners whose own retries are not in the report.
var hidesRetries = map[string]string{
	"jest": "Jest", "vitest": "Vitest", "pytest": "pytest", "rspec": "RSpec", "cypress": "Cypress",
}

func (c *checkup) checkReports(patterns []string, opt junit.Options) {
	c.section("Reports")
	files, err := expand(patterns)
	if err != nil {
		c.problem(err.Error(), "Run the tests first, and compare the pattern with the path that your test runner writes to.\nPut a pattern in quotes, so that flaketrap and not your shell reads it.")
		return
	}
	var (
		all     []junit.Result
		runners []string
		good    int
		oldest  time.Time
	)
	for _, f := range files {
		rs, err := parseFile(f, opt)
		if err != nil {
			fix := "Is the file complete? A test process that is killed leaves half a report."
			if errors.Is(err, junit.ErrNotJUnit) {
				fix = "This is another kind of XML, such as coverage. Make the pattern narrower."
			}
			c.problem(fmt.Sprintf("Cannot read %s: %v", filepath.ToSlash(f), errors.Unwrap(err)), fix)
			continue
		}
		good++
		all = append(all, rs...)
		if info, err := os.Stat(f); err == nil && (oldest.IsZero() || info.ModTime().Before(oldest)) {
			oldest = info.ModTime()
		}
	}
	if good == 0 {
		return
	}
	all = junit.Combine(all)
	failed, noName := 0, 0
	for _, r := range all {
		if r.Outcome == junit.Failed {
			failed++
		}
		if r.Name == "" {
			noName++
		}
		if r.Runner != "" && !slices.Contains(runners, r.Runner) {
			runners = append(runners, r.Runner)
		}
	}
	if len(all) == 0 {
		c.problem(fmt.Sprintf("%s without a single test.", plural(good, "report")), "Check that the runner found your tests.")
		return
	}
	by := ""
	if len(runners) > 0 {
		by = ", written by " + strings.Join(runners, " and ")
	}
	c.ok("%s with %s, %d failed%s", plural(good, "report"), plural(len(all), "test"), failed, by)
	if noName > 0 {
		c.problem(fmt.Sprintf("%s without a name.", plural(noName, "test")), "Check the settings of the JUnit reporter.")
	}
	if age := time.Since(oldest); age > 24*time.Hour {
		c.note("the oldest report is %d days old; delete old reports before each run, or their results are sent again", int(age.Hours()/24))
	}
	if len(runners) == 0 {
		c.note("flaketrap does not recognize the test runner, so there is no command to reproduce a failure")
	}
	for _, r := range runners {
		if n := hidesRetries[r]; n != "" {
			c.note("%s leaves its own retries out of the report. If you use them, let flaketrap rerun failed tests instead: https://invincible2511.github.io/flaketrap/tasks/retries/", n)
		}
	}
}

func (c *checkup) checkQuarantineFile(name string) {
	if _, err := os.Stat(name); err != nil {
		return
	}
	c.section("Quarantine file " + name)
	f, err := quarantine.ReadFile(name)
	if err != nil {
		c.problem(err.Error(), "Write it again with \"flaketrap quarantine export\".")
		return
	}
	expired := 0
	for _, e := range f.Tests {
		if !e.Active(c.now()) {
			expired++
		}
	}
	c.ok("%s", plural(len(f.Tests), "test"))
	if expired > 0 {
		c.note("%d of them expired and are not muted any more", expired)
	}
}
