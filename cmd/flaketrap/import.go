package main

import (
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/github"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/report"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func (a *app) importCmd(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "github" {
		return a.importGitHub(ctx, args[1:])
	}
	if len(args) > 0 && slices.Contains([]string{"-h", "-help", "--help"}, args[0]) {
		return a.importGitHub(ctx, args[:1])
	}
	return usagef(`import: say where from: "flaketrap import github"`)
}

// importFlags are the choices of what to import.
type importFlags struct {
	repo, workflow, artifact, suite *string
	days, limit                     *int
	dryRun, forks                   *bool
}

func (a *app) importGitHub(ctx context.Context, args []string) error {
	fs := a.newFlagSet("import github", `import github [flags]

Reads the JUnit reports of past GitHub Actions runs, so that flaketrap knows
your flaky tests right away. It needs reports that a workflow stored with
actions/upload-artifact, and looks into the artifacts to find them. Without
-server it keeps the results in the local database and lists the FLAKY and
BROKEN tests.

It runs with your own GitHub login: GH_TOKEN, GITHUB_TOKEN or that of the gh
command. It only reads, and the flaketrap server never gets the login.

Run it again at any time, it only gets what is new. A workflow run that
flaketrap got directly from the CI is left out.`)
	var (
		f = importFlags{
			repo:     fs.String("repo", "", "repository `owner/name` (default that of the current directory)"),
			workflow: fs.String("workflow", "", "only the workflow with this `file` name, for example ci.yml"),
			artifact: fs.String("artifact", "", "only artifacts whose name matches this `pattern`, for example 'junit-*'; what * and ? stand for becomes the variant"),
			suite:    fs.String("suite", "", "test suite `name` (default the name of the workflow file)"),
			days:     fs.Int("days", 14, "go back this many `days`; scoring looks at 14"),
			limit:    fs.Int("limit", 300, "import at most this `number` of workflow runs, the newest first"),
			forks:    fs.Bool("forks", false, "also pull requests from forks; their authors decide what is in the reports"),
			dryRun:   fs.Bool("dry-run", false, "only show what would be imported"),
		}
		db        = a.dbFlag(fs, "; ignored with -server")
		server    = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` to upload to instead of a local database (env FLAKETRAP_SERVER)")
		token     = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		protected = fs.String("protected", "main,master", "without -server: comma-separated protected branch `patterns`; the default branch of the repository is always one")
		strip     listFlag
		redact    listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("import github: takes no arguments, got %d", fs.NArg())
	}
	if *f.days < 1 || *f.days > 90 {
		return usagef("import github: -days must be 1 to 90; GitHub keeps artifacts no longer")
	}
	if *f.limit < 1 {
		return usagef("import github: -limit must be at least 1")
	}
	opt, err := parseOptions(strip, redact)
	if err != nil {
		return err
	}
	gh, err := a.github(ctx, *f.repo)
	if err != nil {
		return fmt.Errorf("import github: %w", err)
	}
	im := &importer{app: a, gh: gh, flags: f, opt: opt}
	if *server != "" {
		c := a.client(*server, *token)
		im.known = func(ctx context.Context) ([]store.CIRun, error) {
			runs, err := c.CIRuns(ctx, gh.Repo)
			var se *api.StatusError
			if errors.As(err, &se) && se.Code == http.StatusNotFound {
				return nil, errors.New("the flaketrap server is too old for this; upgrade it to v0.0.7 or later")
			}
			return runs, err
		}
		im.save = func(ctx context.Context, m api.UploadMeta, r importedReport) (bool, error) {
			res, err := c.Upload(ctx, m, r.files)
			return res.Duplicate, err
		}
		if err := im.run(ctx); err != nil {
			return fmt.Errorf("import github: %w", err)
		}
		if im.saved > 0 {
			fmt.Fprintf(a.stdout, "The server scores them now. See %s\n", strings.TrimRight(*server, "/"))
		}
		return nil
	}

	if *f.dryRun && !strings.Contains(*db, "://") {
		// Opening a database creates it.
		if _, err := os.Stat(*db); err != nil {
			im.known = func(context.Context) ([]store.CIRun, error) { return nil, nil }
			return im.run(ctx)
		}
	}
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	im.known = func(ctx context.Context) ([]store.CIRun, error) { return st.CIRuns(ctx, gh.Repo) }
	im.save = func(ctx context.Context, m api.UploadMeta, r importedReport) (bool, error) {
		sums := make([]string, len(r.files))
		for i, file := range r.files {
			if sums[i], err = hashFile(file); err != nil {
				return false, err
			}
		}
		res, err := st.Ingest(ctx, store.Run{
			Repo: m.Repo, Suite: m.Suite, SHA: m.SHA, Tree: m.Tree, Branch: m.Branch, PR: m.PR,
			CIRunID: m.RunID, CIJob: m.Job, CIAttempt: m.Attempt, Variant: m.Variant,
			StartedAt: m.StartedAt, CommitTime: m.CommitTime, Cancelled: m.Cancelled, IdemKey: api.IdemKey(m, sums),
		}, r.results)
		return res.Duplicate, err
	}
	if err := im.run(ctx); err != nil {
		return fmt.Errorf("import github: %w", err)
	}
	if *f.dryRun {
		return nil
	}
	patterns := splitList(*protected)
	if main, err := gh.DefaultBranch(ctx); err != nil {
		a.log.Warn("could not read the default branch", "err", err)
	} else if !store.ProtectedBranches(patterns)(main, 0) {
		patterns = append(patterns, main)
		im.say("Scoring with %s as a protected branch. Other commands need -protected %s for that.", main, strings.Join(patterns, ","))
	}
	if err := a.scoreNew(ctx, st, store.ProtectedBranches(patterns)); err != nil {
		return err
	}
	rows, err := st.Statuses(ctx, store.Filter{Repo: gh.Repo, Suite: *f.suite, States: []score.State{score.Flaky, score.Broken}}, a.now().UTC())
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		if im.saved > 0 {
			fmt.Fprintln(a.stdout, "No test is FLAKY or BROKEN in these runs.")
		}
		return nil
	}
	fmt.Fprintln(a.stdout)
	return report.Write(a.stdout, "text", rows)
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// github returns a client for repo, or for the repository of the current
// directory.
func (a *app) github(ctx context.Context, repo string) (*github.Client, error) {
	host := "github.com"
	if repo == "" {
		repo = a.getenv("GITHUB_REPOSITORY")
	}
	if repo == "" {
		remote, err := git(ctx, "config", "--get", "remote.origin.url")
		if err != nil {
			return nil, usageError{"import github: which repository? Use -repo owner/name"}
		}
		host, repo = splitRemote(remote)
	}
	if !repoName.MatchString(repo) || strings.Contains(repo, "..") {
		return nil, usageError{"import github: -repo must look like owner/name"}
	}
	base := a.getenv("GITHUB_API_URL")
	if base != "" {
		host = ""
	}
	token := a.githubToken(ctx, host)
	if token == "" {
		return nil, errors.New(`no GitHub login found; run "gh auth login", or set GH_TOKEN to a token that may read Actions`)
	}
	if base == "" {
		base = github.PublicAPI
		if host != "github.com" {
			base = "https://" + host + "/api/v3"
		}
	}
	return github.NewClient(base, repo, token, "flaketrap/"+buildVersion()), nil
}

// githubToken finds the login for host; "" is the server that GITHUB_API_URL
// names. A clone decides about any other host, so that one never gets the
// token for github.com, and that of a company server only if GH_HOST names it.
func (a *app) githubToken(ctx context.Context, host string) string {
	names := []string{"GH_TOKEN", "GITHUB_TOKEN"}
	if host != "" && host != "github.com" {
		names = nil
		if strings.EqualFold(a.getenv("GH_HOST"), host) {
			names = []string{"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}
		}
	}
	for _, n := range names {
		if t := a.getenv(n); t != "" {
			return t
		}
	}
	if host == "" || a.ghToken == nil {
		return ""
	}
	return a.ghToken(ctx, host)
}

// ghToken asks the gh command for its login.
func ghToken(ctx context.Context, host string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", host)
	// With one of these, gh returns it for any host.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.ContainsFunc([]string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"},
			func(t string) bool { return strings.EqualFold(name, t) })
	})
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// splitRemote reads host and owner/name from https://user@host/owner/name.git
// or user@host:owner/name.git.
func splitRemote(remote string) (host, repo string) {
	remote = strings.TrimSpace(remote)
	if _, after, ok := strings.Cut(remote, "://"); ok {
		host, repo, _ = strings.Cut(after, "/")
		host = host[strings.LastIndexByte(host, '@')+1:]
		if strings.HasPrefix(remote, "ssh://") {
			host, _, _ = strings.Cut(host, ":")
		}
	} else {
		host, repo, _ = strings.Cut(remote, ":")
		host = host[strings.LastIndexByte(host, '@')+1:]
	}
	host = strings.ToLower(host)
	if host == "ssh.github.com" || host == "www.github.com" {
		host = "github.com"
	}
	return host, strings.TrimSuffix(strings.Trim(repo, "/"), ".git")
}

// importer brings the reports of past workflow runs into flaketrap.
type importer struct {
	*app
	gh    *github.Client
	flags importFlags
	opt   junit.Options

	known func(context.Context) ([]store.CIRun, error)
	save  func(context.Context, api.UploadMeta, importedReport) (duplicate bool, err error)

	pulls []github.Pull
	saved int
	// ofForks counts the runs that were left out.
	ofForks atomic.Int64
	// unpacked bounds the reports that are on the disk and in memory.
	unpacked budget
}

// importJob is one artifact to import.
type importJob struct {
	artifact github.Artifact
	run      github.Run
	suite    string
	variant  string
}

// importedReport is one upload: the reports of an artifact, or a part of them.
type importedReport struct {
	variant string
	files   []string
	results []junit.Result
}

// artifactJob marks a stored run as imported. GitHub allows no space in the ID
// of a job, so a direct upload never looks like this.
const artifactJob = "artifact "

func (im *importer) run(ctx context.Context) error {
	jobs, err := im.plan(ctx)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		return nil
	}
	if *im.flags.dryRun {
		return nil
	}
	return im.load(ctx, jobs)
}

func (im *importer) say(format string, args ...any) { fmt.Fprintf(im.stderr, format+"\n", args...) }

// plan finds the artifacts to import, the oldest run first.
func (im *importer) plan(ctx context.Context) ([]importJob, error) {
	have, err := im.known(ctx)
	if err != nil {
		return nil, err
	}
	// The runs that the CI uploaded itself, and the artifacts imported before.
	direct, imported := map[string]bool{}, map[store.CIRun]bool{}
	for _, r := range have {
		if strings.HasPrefix(r.Job, artifactJob) {
			imported[r] = true
		} else {
			direct[r.RunID] = true
		}
	}

	since := im.now().UTC().AddDate(0, 0, -*im.flags.days)
	im.say("Looking for test reports of %s since %s", im.gh.Repo, since.Format("2 January"))
	all, err := im.gh.Artifacts(ctx, since)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(a github.Artifact) bool { return a.Expired || a.Size == 0 })
	if len(all) == 0 {
		im.say("No workflow run stored an artifact. Store the reports with actions/upload-artifact, or send them with the flaketrap action.")
		return nil, nil
	}
	if !*im.flags.forks {
		// Before anything else, because an artifact of a fork could also change
		// what the import thinks of the others.
		left := map[int64]bool{}
		all = slices.DeleteFunc(all, func(a github.Artifact) bool {
			if a.OfFork() {
				left[a.Run.ID] = true
			}
			return a.OfFork()
		})
		im.ofForks.Add(int64(len(left)))
	}
	defer func() {
		if n := im.ofForks.Load(); n > 0 {
			im.say("Left out %s of forks, whose authors decide what is in the reports. Get them with -forks.", plural(int(n), "workflow run"))
		}
	}()
	if len(all) == 0 {
		im.say("Nothing to import.")
		return nil, nil
	}
	withReports, variantOf, err := im.choose(ctx, all)
	if err != nil {
		return nil, err
	}
	if len(withReports) == 0 {
		return nil, nil
	}

	byRun := map[int64][]github.Artifact{}
	for _, a := range withReports {
		if !direct[strconv.FormatInt(a.Run.ID, 10)] {
			byRun[a.Run.ID] = append(byRun[a.Run.ID], a)
		}
	}
	ids := make([]int64, 0, len(byRun))
	for id := range byRun {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int { return cmp.Compare(b, a) })

	var jobs []importJob
	runs, more := 0, false
	for len(ids) > 0 {
		if runs >= *im.flags.limit {
			more = true
			break
		}
		batch := ids[:min(len(ids), max(*im.flags.limit-runs, github.Parallel), 4*github.Parallel)]
		ids = ids[len(batch):]
		found := make([][]importJob, len(batch))
		if err := github.Each(ctx, len(batch), func(ctx context.Context, i int) (err error) {
			found[i], err = im.jobsOf(ctx, batch[i], byRun[batch[i]], imported)
			return err
		}); err != nil {
			return nil, err
		}
		for _, js := range found {
			if len(js) == 0 {
				continue
			}
			if runs == *im.flags.limit {
				more = true
				break
			}
			runs++
			jobs = append(jobs, js...)
		}
	}
	if len(jobs) == 0 {
		im.say("Nothing new to import.")
		return nil, nil
	}
	for i := range jobs {
		jobs[i].variant = variantOf(jobs[i])
	}
	if err := im.name(jobs); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(jobs, func(j importJob) bool { return j.run.OfPullRequest() && len(j.run.PullRequests) != 1 }) {
		if im.pulls, err = im.gh.Pulls(ctx, since); err != nil {
			// Only the number of the pull request is missing then.
			im.log.Warn("could not read the pull requests", "err", err)
		}
	}
	slices.SortStableFunc(jobs, func(a, b importJob) int {
		return cmp.Or(a.run.StartedAt.Compare(b.run.StartedAt), cmp.Compare(a.artifact.ID, b.artifact.ID))
	})
	im.describe(jobs, runs)
	if more {
		im.say("Older runs are left out. Get more with -limit.")
	}
	return jobs, nil
}

var digits = regexp.MustCompile(`[0-9]+`)

const (
	// maxKinds bounds how many kinds of artifacts are looked into.
	maxKinds = 60
	// looks is how many artifacts of a kind are tried, because the build can
	// break before the tests.
	looks = 3
)

// choose returns the artifacts that hold JUnit reports, and how to get the
// variant of each. With -artifact it goes by the name, otherwise it looks into
// one artifact of each kind.
func (im *importer) choose(ctx context.Context, all []github.Artifact) ([]github.Artifact, func(importJob) string, error) {
	if pattern := *im.flags.artifact; pattern != "" {
		re := artifactPattern(pattern)
		var out []github.Artifact
		for _, a := range all {
			if re.MatchString(a.Name) {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			im.say("No artifact matches %q. There are: %s", pattern, strings.Join(kindNames(all), ", "))
		}
		return out, func(j importJob) string {
			var parts []string
			for _, p := range re.FindStringSubmatch(j.artifact.Name)[1:] {
				if p = cleanName(p, j.run); p != "" {
					parts = append(parts, p)
				}
			}
			return strings.Join(parts, "-")
		}, nil
	}

	kindOf := func(a github.Artifact) string {
		return digits.ReplaceAllString(cleanName(a.Name, github.Run{ID: a.Run.ID, HeadSHA: a.Run.HeadSHA}), "#")
	}
	kinds := map[string][]github.Artifact{}
	for _, a := range all {
		k := kindOf(a)
		kinds[k] = append(kinds[k], a)
	}
	names := make([]string, 0, len(kinds))
	for k := range kinds {
		names = append(names, k)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(kinds[b]), len(kinds[a])), cmp.Compare(a, b))
	})
	if len(names) > maxKinds {
		im.say("There are %d kinds of artifacts; looking into the %d most frequent. Use -artifact to name others.", len(names), maxKinds)
		names = names[:maxKinds]
	}
	has := make([]bool, len(names))
	if err := github.Each(ctx, len(names), func(ctx context.Context, i int) error {
		kind := kinds[names[i]]
		for _, a := range kind[:min(looks, len(kind))] {
			found, err := im.hasReports(ctx, a)
			if err != nil {
				return err
			}
			if found {
				has[i] = true
				break
			}
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	var out []github.Artifact
	for i, k := range names {
		if has[i] {
			out = append(out, kinds[k]...)
		}
	}
	if len(out) == 0 {
		im.say("No artifact holds JUnit reports. There are: %s", strings.Join(kindNames(all), ", "))
		im.say("See https://invincible2511.github.io/flaketrap/runners/other/ for how to write them.")
	}
	// A test that fails on one system only would look flaky if systems were
	// not told apart, so every name is a variant unless there is just one.
	single := len(slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for _, a := range out {
			if !yield(cleanName(a.Name, github.Run{ID: a.Run.ID, HeadSHA: a.Run.HeadSHA})) {
				return
			}
		}
	}))) == 1
	return out, func(j importJob) string {
		if single {
			return ""
		}
		return cleanName(j.artifact.Name, j.run)
	}, nil
}

// hasReports looks for a JUnit report in an artifact.
func (im *importer) hasReports(ctx context.Context, a github.Artifact) (bool, error) {
	files, err := im.gh.XMLFiles(ctx, a)
	if err != nil {
		if ctx.Err() != nil || fatal(err) {
			return false, err
		}
		im.log.Warn("could not look into an artifact", "err", err)
		return false, nil
	}
	for _, f := range files[:min(5, len(files))] {
		r, err := f.Open()
		if err != nil {
			continue
		}
		ok := junit.IsReport(r)
		r.Close()
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// fatal reports whether an error of GitHub will come back for every artifact.
func fatal(err error) bool {
	var se *github.StatusError
	return errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden)
}

// artifactPattern translates a pattern in which * stands for any text and ?
// for one character. It captures both, because they can tell variants apart.
func artifactPattern(p string) *regexp.Regexp {
	p = regexp.QuoteMeta(p)
	p = strings.NewReplacer(`\*`, `(.*)`, `\?`, `(.)`).Replace(p)
	return regexp.MustCompile(`^(?s:` + p + `)$`)
}

var nameParts = regexp.MustCompile(`[A-Za-z0-9]+`)

// cleanName removes what differs in every run from the name of an artifact:
// the commit, and the ID and number of the run. Short numbers stay, because
// they are more likely a version.
func cleanName(name string, run github.Run) string {
	id, number := strconv.FormatInt(run.ID, 10), strconv.Itoa(run.Number)
	out := nameParts.ReplaceAllStringFunc(name, func(p string) string {
		if p == id || p == number && len(p) >= 3 || len(p) >= 7 && strings.HasPrefix(run.HeadSHA, strings.ToLower(p)) {
			return ""
		}
		return p
	})
	if out == name {
		return name
	}
	return tidyName(out)
}

// tidyName removes separators that have nothing between them any more.
func tidyName(s string) string {
	for _, sep := range []string{"-", "_", ".", " ", "/"} {
		for strings.Contains(s, sep+sep) {
			s = strings.ReplaceAll(s, sep+sep, sep)
		}
	}
	return strings.Trim(s, "-_. /")
}

var (
	// retried is the part of a name that marks another attempt.
	retried = regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:retry|retries|reruns?|attempt|try)[-_. ]?[0-9]*($|[^a-z0-9])`)
	// stamp is a date or a UUID.
	stamp = regexp.MustCompile(`(?i)[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|\b[0-9]{8}T[0-9]+Z?`)
	// serial is a number or a hash that is probably different in each run.
	serial = regexp.MustCompile(`(?i)^(?:[0-9]{5,}|[0-9a-f]*[0-9][0-9a-f]*)$`)
)

// stableName returns what of a file name can tell jobs apart: not the attempt,
// and not what differs in every run.
func stableName(s string) string {
	s = stamp.ReplaceAllString(retried.ReplaceAllString(s, "$1$2"), "")
	return tidyName(nameParts.ReplaceAllStringFunc(s, func(p string) string {
		if len(p) >= 5 && serial.MatchString(p) && (len(p) >= 7 || strings.Trim(p, "0123456789") == "") {
			return ""
		}
		return p
	}))
}

// kindNames lists some names of artifacts for a message.
func kindNames(all []github.Artifact) []string {
	var out []string
	for _, a := range all {
		if !slices.Contains(out, a.Name) {
			if len(out) == 10 {
				return append(out, "...")
			}
			out = append(out, a.Name)
		}
	}
	return out
}

// events are what starts a workflow that tests the commit GitHub names. Others,
// such as workflow_run, can hold the reports of any code.
var events = []string{"push", "pull_request", "pull_request_target", "merge_group", "schedule", "workflow_dispatch"}

// jobsOf returns the artifacts of one workflow run that are to be imported,
// each with the attempt that stored it.
func (im *importer) jobsOf(ctx context.Context, id int64, artifacts []github.Artifact, imported map[store.CIRun]bool) ([]importJob, error) {
	last, err := im.gh.Run(ctx, id)
	var se *github.StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return nil, nil // deleted in the meantime
	}
	if err != nil {
		return nil, fmt.Errorf("workflow run %d: %w", id, err)
	}
	if last.Status != "completed" || !slices.Contains(events, last.Event) {
		return nil, nil
	}
	if !*im.flags.forks && !strings.EqualFold(last.HeadRepo.FullName, im.gh.Repo) {
		im.ofForks.Add(1)
		return nil, nil
	}
	if w := *im.flags.workflow; w != "" && last.Workflow() != strings.TrimSuffix(strings.TrimSuffix(path.Base(w), ".yml"), ".yaml") {
		return nil, nil
	}
	attempts := []github.Run{last}
	oldest := slices.MinFunc(artifacts, func(a, b github.Artifact) int { return a.CreatedAt.Compare(b.CreatedAt) })
	for n := last.Attempt - 1; n > 0 && oldest.CreatedAt.Before(attempts[0].StartedAt); n-- {
		r, err := im.gh.Attempt(ctx, id, n)
		if err != nil {
			return nil, fmt.Errorf("attempt %d of workflow run %d: %w", n, id, err)
		}
		attempts = slices.Insert(attempts, 0, r)
	}
	var out []importJob
	for _, a := range artifacts {
		run := attempts[0]
		for _, r := range attempts[1:] {
			if !a.CreatedAt.Before(r.StartedAt) {
				run = r
			}
		}
		if imported[store.CIRun{RunID: strconv.FormatInt(id, 10), Attempt: run.Attempt, Job: artifactJob + a.Name}] {
			continue
		}
		out = append(out, importJob{artifact: a, run: run})
	}
	return out, nil
}

// name gives each job its suite.
func (im *importer) name(jobs []importJob) error {
	var workflows []string
	for i, j := range jobs {
		w := j.run.Workflow()
		if !slices.Contains(workflows, w) {
			workflows = append(workflows, w)
		}
		jobs[i].suite = cmp.Or(*im.flags.suite, w)
	}
	if *im.flags.suite != "" && len(workflows) > 1 {
		slices.Sort(workflows)
		return usagef("import github: these workflows have test reports: %s. Choose one with -workflow for the suite %q, or a test that fails in only one of them looks flaky",
			strings.Join(workflows, ", "), *im.flags.suite)
	}
	return nil
}

// describe prints a line for each suite and variant.
func (im *importer) describe(jobs []importJob, runs int) {
	type group struct{ suite, variant string }
	count, size := map[group]int{}, int64(0)
	var groups []group
	for _, j := range jobs {
		g := group{j.suite, j.variant}
		if count[g]++; count[g] == 1 {
			groups = append(groups, g)
		}
		size += j.artifact.Size
	}
	slices.SortFunc(groups, func(a, b group) int {
		return cmp.Or(cmp.Compare(a.suite, b.suite), cmp.Compare(a.variant, b.variant))
	})
	im.say("Found %s with reports, %s in %s:", plural(runs, "workflow run"), plural(len(jobs), "artifact"), megabytes(size))
	for i, g := range groups {
		if i == 20 {
			im.say("  ... and %d more", len(groups)-i)
			break
		}
		name := "suite " + g.suite
		if g.variant != "" {
			name += ", variant " + g.variant
		}
		im.say("  %s: %s", name, plural(count[g], "artifact"))
	}
}

func plural(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

func megabytes(n int64) string {
	if n < 1<<20 {
		return "less than 1 MB"
	}
	return fmt.Sprintf("%d MB", n>>20)
}

// loadAhead is how many megabytes of artifacts are downloaded and read at the
// same time, which bounds the memory. Small ones mostly wait for the network.
const loadAhead = 64

// maxUnpacked is how many megabytes of reports are unpacked at the same time.
const maxUnpacked = 1024

// weight is the part of loadAhead that an artifact takes.
func (j importJob) weight() int { return min(int(j.artifact.Size>>20)+1, loadAhead) }

// load downloads the artifacts in parallel and saves them in order.
func (im *importer) load(ctx context.Context, jobs []importJob) error {
	dir, err := os.MkdirTemp("", "flaketrap-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithCancel(ctx)
	type loaded struct {
		reports []importedReport
		dir     string
		broken  int
		size    int
		err     error
	}
	queue := make(chan chan loaded, github.Parallel-1)
	im.unpacked = newBudget(maxUnpacked, len(jobs))
	room := make(chan struct{}, loadAhead)
	// The files are open until every download has ended.
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		defer close(queue)
		finished := make(chan struct{}, len(jobs))
		started := 0
		defer func() {
			for range started {
				<-finished
			}
		}()
		for i, j := range jobs {
			for range j.weight() {
				select {
				case room <- struct{}{}:
				case <-ctx.Done():
					return
				}
			}
			out := make(chan loaded, 1)
			select {
			case queue <- out:
			case <-ctx.Done():
				return
			}
			started++
			go func() {
				defer func() { finished <- struct{}{} }()
				d := filepath.Join(dir, strconv.Itoa(i))
				l := loaded{dir: d}
				l.reports, l.broken, l.size, l.err = im.download(ctx, i, j, d)
				out <- l
			}()
		}
	}()

	var tests, failed, empty int
	last := time.Now()
	for i, j := range jobs {
		next, ok := <-queue
		if !ok {
			return ctx.Err()
		}
		l := <-next
		if l.err != nil {
			if ctx.Err() != nil || fatal(l.err) {
				return l.err
			}
			im.log.Warn("skipping an artifact", "name", j.artifact.Name, "run", j.run.ID, "err", l.err)
			failed++
		}
		if l.err == nil && len(l.reports) == 0 {
			empty++
		}
		if l.broken > 0 {
			im.log.Warn("skipping unreadable reports", "files", l.broken, "artifact", j.artifact.Name, "run", j.run.ID)
		}
		for i, r := range l.reports {
			m := im.meta(j)
			m.Variant = store.JoinVariant(j.variant, r.variant)
			if i < len(l.reports)-1 {
				// Only the last part has the name that plan looks for, so an
				// import that stops before it starts again with this artifact.
				// GitHub allows no colon in names.
				m.Job += ":" + strconv.Itoa(i+1)
			}
			_, err := im.save(ctx, m, r)
			var se *api.StatusError
			if errors.As(err, &se) && slices.Contains([]int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity}, se.Code) {
				// It would fail each time, and nothing after it would arrive.
				im.log.Warn("skipping an artifact that the server refuses", "name", j.artifact.Name, "run", j.run.ID, "err", err)
				failed++
				break
			}
			if err != nil {
				return fmt.Errorf("save the results of workflow run %d: %w", j.run.ID, err)
			}
			im.saved++
			tests += len(r.results)
		}
		os.RemoveAll(l.dir)
		im.unpacked.release(l.size)
		for range j.weight() {
			<-room
		}
		if time.Since(last) > 5*time.Second {
			last = time.Now()
			im.say("%d of %d artifacts done", i+1, len(jobs))
		}
	}
	line := fmt.Sprintf("Imported %d test results from %s.", tests, plural(len(jobs)-failed-empty, "artifact"))
	if failed > 0 {
		line += fmt.Sprintf(" %d could not be read.", failed)
	}
	if empty > 0 {
		line += fmt.Sprintf(" %d had no reports.", empty)
	}
	fmt.Fprintln(im.stdout, line)
	return nil
}

func (im *importer) meta(j importJob) api.UploadMeta {
	m := api.UploadMeta{
		Repo: im.gh.Repo, Suite: j.suite, SHA: j.run.HeadSHA, Branch: j.run.HeadBranch,
		RunID: strconv.FormatInt(j.run.ID, 10), Attempt: j.run.Attempt, Job: artifactJob + j.artifact.Name,
		StartedAt: j.run.StartedAt.UTC(), Cancelled: j.run.Conclusion == "cancelled",
	}
	if !j.run.OfPullRequest() {
		m.CommitTime = j.run.HeadCommit.Time.UTC()
		if api.ValidTree(j.run.HeadCommit.Tree) {
			m.Tree = j.run.HeadCommit.Tree
		}
		return m
	}
	// These runs test a merge with the target branch, but GitHub only names
	// the last commit of the pull request. Two runs of it can have tested
	// different code, so each run stands for itself. Its attempts share the
	// code.
	m.SHA += "-run" + m.RunID
	if m.PR = im.pull(j.run); m.PR == 0 {
		// Never the name alone: a fork can call its branch main.
		owner, _, _ := strings.Cut(j.run.HeadRepo.FullName, "/")
		m.Branch = cmp.Or(owner, "unknown") + ":" + m.Branch
	}
	return m
}

// pull returns the number of the pull request that a run tested, or 0 if that
// is not certain.
func (im *importer) pull(r github.Run) int {
	if len(r.PullRequests) == 1 {
		return r.PullRequests[0].Number
	}
	n := 0
	for _, p := range im.pulls {
		if p.Head.Ref != r.HeadBranch || p.Head.Repo.FullName != r.HeadRepo.FullName ||
			p.CreatedAt.After(r.CreatedAt.Add(time.Minute)) || p.ClosedAt != nil && p.ClosedAt.Before(r.CreatedAt) {
			continue
		}
		if n != 0 {
			return 0
		}
		n = p.Number
	}
	return n
}

// budget hands out megabytes in the order of the jobs. Each job waits only for
// earlier ones, which are saved first, so no two wait for each other.
type budget struct {
	room  chan struct{}
	turns []chan struct{}
}

func newBudget(megabytes, jobs int) budget {
	b := budget{room: make(chan struct{}, megabytes), turns: make([]chan struct{}, jobs+1)}
	for i := range b.turns {
		b.turns[i] = make(chan struct{})
	}
	close(b.turns[0])
	return b
}

// take reserves room for so many bytes, or all there is, and returns the
// megabytes to release.
func (b budget) take(ctx context.Context, job int, bytes uint64) (int, error) {
	defer close(b.turns[job+1])
	select {
	case <-b.turns[job]:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	want := int(min((bytes+1<<20-1)>>20, uint64(cap(b.room))))
	for n := range want {
		select {
		case b.room <- struct{}{}:
		case <-ctx.Done():
			return n, ctx.Err()
		}
	}
	return want, nil
}

func (b budget) release(n int) {
	for range n {
		<-b.room
	}
}

// download stores the JUnit reports of an artifact in dir and parses them. It
// also returns the number of files that it could not read, and what it took
// from the budget.
func (im *importer) download(ctx context.Context, i int, j importJob, dir string) (reports []importedReport, broken, size int, err error) {
	files, err := im.gh.XMLFiles(ctx, j.artifact)
	var bytes uint64
	for _, f := range files {
		bytes += min(f.UncompressedSize64, uint64(junit.DefaultLimits.MaxBytes))
	}
	size, terr := im.unpacked.take(ctx, i, bytes)
	if err = cmp.Or(err, terr); err != nil || len(files) == 0 {
		return nil, 0, size, err
	}
	reports, broken, err = im.unpack(files, dir)
	return reports, broken, size, err
}

func (im *importer) unpack(files []*zip.File, dir string) ([]importedReport, int, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, 0, err
	}
	broken := 0
	var parsed []reportFile
	left, cases := junit.DefaultLimits.MaxBytes, junit.DefaultLimits.MaxCases
	var firstErr error
	for i, f := range files {
		name := filepath.Join(dir, strconv.Itoa(i)+".xml")
		n, ok, err := extract(f, name, left)
		if err != nil {
			return nil, 0, err
		}
		if left -= n; !ok {
			continue
		}
		rs, err := parseFile(name, im.opt)
		if err != nil {
			if broken++; firstErr == nil {
				firstErr = err
			}
			continue
		}
		if cases -= len(rs); cases < 0 {
			return nil, 0, fmt.Errorf("it has more than %d tests", junit.DefaultLimits.MaxCases)
		}
		inZip := strings.ReplaceAll(f.Name, `\`, "/")
		parsed = append(parsed, reportFile{name, path.Dir(inZip), strings.TrimSuffix(path.Base(inZip), path.Ext(inZip)), rs})
	}
	if len(parsed) == 0 {
		return nil, 0, firstErr
	}
	return separate(parsed), broken, nil
}

// extract writes a file of an artifact to name if it is a JUnit report, and
// returns how many bytes it has. More than limit is an error.
func extract(f *zip.File, name string, limit int64) (n int64, ok bool, err error) {
	r, err := f.Open()
	if err != nil {
		return 0, false, err
	}
	defer r.Close()
	w, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	// The beginning tells whether the rest is worth the download.
	n, err = io.CopyN(w, r, min(64<<10, limit+1))
	if err != nil && err != io.EOF {
		return n, false, err
	}
	whole := err == io.EOF
	if _, err := w.Seek(0, io.SeekStart); err != nil {
		return n, false, err
	}
	if !junit.IsReport(w) {
		return n, false, nil
	}
	if _, err := w.Seek(0, io.SeekEnd); err != nil {
		return n, false, err
	}
	tooLarge := fmt.Errorf("its reports are larger than %d MB", junit.DefaultLimits.MaxBytes>>20)
	if f.UncompressedSize64 > uint64(limit) {
		return n, false, tooLarge
	}
	if !whole {
		more, err := io.Copy(w, io.LimitReader(r, limit-n+1))
		if n += more; err != nil {
			return n, false, err
		}
	}
	if n > limit {
		return n, false, tooLarge
	}
	return n, true, nil
}

type reportFile struct {
	path, dir, name string
	results         []junit.Result
}

// separate combines the reports of an artifact. If different reports have the
// same test, the artifact can hold the results of several jobs, for example of
// all systems. As one upload, a test that fails on one of them would look
// flaky. So each directory becomes a variant, and within one each file that
// shares a test with another. Names that only tell attempts apart do not count:
// that a test failed first and passed then is what the import looks for.
func separate(files []reportFile) []importedReport {
	type test struct{ key, variant string }
	type place struct{ dir, key, variant string }
	dirOf, fileOf := map[test]string{}, map[place]int{}
	several, shared := false, make([]bool, len(files))
	for i, f := range files {
		for _, r := range f.results {
			t := test{r.Key, r.Variant}
			if d, ok := dirOf[t]; ok && d != f.dir {
				several = true
			}
			dirOf[t] = f.dir
			p := place{f.dir, r.Key, r.Variant}
			if other, ok := fileOf[p]; ok && other != i {
				shared[other], shared[i] = true, true
			} else {
				fileOf[p] = i
			}
		}
	}
	names := map[string][]string{} // of the files that share tests, by directory
	for i, f := range files {
		if n := stableName(f.name); shared[i] && n != "" && !slices.Contains(names[f.dir], n) {
			names[f.dir] = append(names[f.dir], n)
		}
	}
	byVariant := map[string]*importedReport{}
	var order []string
	for i, f := range files {
		v := ""
		if several && f.dir != "." {
			v = stableName(f.dir)
		}
		if shared[i] && len(names[f.dir]) > 1 {
			v = store.JoinVariant(v, cmp.Or(stableName(f.name), f.name))
		}
		r := byVariant[v]
		if r == nil {
			r = &importedReport{variant: v}
			byVariant[v] = r
			order = append(order, v)
		}
		r.files = append(r.files, f.path)
		r.results = append(r.results, f.results...)
	}
	out := make([]importedReport, len(order))
	for i, v := range order {
		out[i] = *byVariant[v]
		out[i].results = junit.Combine(out[i].results)
	}
	return out
}
