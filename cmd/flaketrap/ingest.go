package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/ci"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

// uploadFlags are shared by ingest and run: where to store a run and the
// metadata that describes it.
type uploadFlags struct {
	db, server, token         *string
	suite, variant, repo, sha *string
	branch, runID, job        *string
	pr, attempt               *int
	at, commitAt, runIDFile   *string
	cancelled                 *bool
	strip, redact             listFlag
}

func (a *app) addUploadFlags(fs *flag.FlagSet) *uploadFlags {
	f := &uploadFlags{
		db:        a.dbFlag(fs, "; ignored with -server"),
		server:    fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` to upload to instead of a local database (env FLAKETRAP_SERVER)"),
		token:     fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)"),
		suite:     fs.String("suite", "", "test suite `name`, for example api (required)"),
		variant:   fs.String("variant", "", "matrix `axis` such as linux or py3.12; scored separately"),
		repo:      fs.String("repo", "", "repository `owner/name`"),
		sha:       fs.String("sha", "", "commit `SHA` under test"),
		branch:    fs.String("branch", "", "branch `name`"),
		pr:        fs.Int("pr", 0, "pull request `number`; 0 for branch builds"),
		runID:     fs.String("run-id", "", "CI run `ID`"),
		job:       fs.String("job", "", "CI job `name`"),
		attempt:   fs.Int("attempt", 0, "CI run attempt `number`"),
		at:        fs.String("time", "", "run start `time` in RFC 3339 (default now)"),
		commitAt:  fs.String("commit-time", "", "commit `time` in RFC 3339, used to order runs"),
		cancelled: fs.Bool("cancelled", false, "the run was cancelled; it is stored but not scored"),
		runIDFile: fs.String("run-id-file", "", "write the stored run ID to this `file`"),
	}
	fs.Var(&f.strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&f.redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	return f
}

// tokenOr returns the -token flag or FLAKETRAP_TOKEN. The token is not a
// flag default so -h never prints it.
func (a *app) tokenOr(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return a.getenv("FLAKETRAP_TOKEN")
}

func (a *app) client(server, token string) *api.Client {
	return api.NewClient(server, a.tokenOr(token), "flaketrap/"+buildVersion())
}

// uploadMeta is the parsed form of uploadFlags.
type uploadMeta struct {
	ci                 ci.Meta
	started, committed time.Time
	opt                junit.Options
}

func (a *app) parseUploadFlags(cmd string, f *uploadFlags) (uploadMeta, error) {
	var m uploadMeta
	if *f.suite == "" {
		return m, usagef("%s: -suite is required", cmd)
	}
	var err error
	if m.started, err = parseTime("time", *f.at, a.now().UTC()); err != nil {
		return m, err
	}
	if m.committed, err = parseTime("commit-time", *f.commitAt, time.Time{}); err != nil {
		return m, err
	}
	if m.opt, err = parseOptions(f.strip, f.redact); err != nil {
		return m, err
	}
	m.ci = ci.Meta{Repo: *f.repo, SHA: *f.sha, Branch: *f.branch, PR: *f.pr, RunID: *f.runID, Job: *f.job, Attempt: *f.attempt,
		CommitTime: m.committed}.Merge(ci.FromEnv(a.getenv))
	m.committed = m.ci.CommitTime
	return m, nil
}

// stored is the outcome of storing one run locally or on a server.
type stored struct {
	runID          int64
	duplicate      bool
	files, skipped int
	total, failed  int
	infraExcluded  bool
}

// storeRun saves a run. With -server the reports are uploaded and parsed
// there; otherwise results, already parsed by the caller, go to the local
// database.
func (a *app) storeRun(ctx context.Context, f *uploadFlags, m uploadMeta, rep reports) (stored, error) {
	tree := gitTree(ctx, m.ci.SHA)
	if *f.server != "" {
		res, err := a.client(*f.server, *f.token).Upload(ctx, api.UploadMeta{
			Repo: m.ci.Repo, Suite: *f.suite, Variant: *f.variant, SHA: m.ci.SHA, Tree: tree, Branch: m.ci.Branch, PR: m.ci.PR,
			RunID: m.ci.RunID, Job: m.ci.Job, Attempt: m.ci.Attempt, StartedAt: m.started, CommitTime: m.committed,
			Cancelled: *f.cancelled,
		}, rep.files, rep.reruns...)
		if err != nil {
			return stored{}, fmt.Errorf("upload: %w", err)
		}
		if len(rep.reruns) > 0 && res.Files <= len(rep.files) {
			a.log.Warn("the server is too old to record reruns; it shows these tests as failed until you upgrade it")
		}
		return stored{res.RunID, res.Duplicate, res.Files, res.Skipped, res.Total, res.Failed, res.InfraExcluded}, nil
	}
	files := slices.Concat(append([][]string{rep.files}, rep.reruns...)...)
	sums := make([]string, 0, len(files))
	for _, file := range files {
		sum, err := hashFile(file)
		if err != nil {
			return stored{}, err
		}
		sums = append(sums, sum)
	}
	key := api.IdemKey(api.UploadMeta{Repo: m.ci.Repo, Suite: *f.suite, Variant: *f.variant, RunID: m.ci.RunID,
		Job: m.ci.Job, Attempt: m.ci.Attempt, SHA: m.ci.SHA, Branch: m.ci.Branch, PR: m.ci.PR}, sums)
	st, err := store.Open(ctx, *f.db)
	if err != nil {
		return stored{}, err
	}
	defer st.Close()
	res, err := st.Ingest(ctx, store.Run{
		Repo: m.ci.Repo, Suite: *f.suite, SHA: m.ci.SHA, Tree: tree, Branch: m.ci.Branch, PR: m.ci.PR,
		CIRunID: m.ci.RunID, CIJob: m.ci.Job, CIAttempt: m.ci.Attempt, Variant: *f.variant,
		StartedAt: m.started, CommitTime: m.committed, Cancelled: *f.cancelled, IdemKey: key,
	}, rep.results)
	if err != nil {
		return stored{}, err
	}
	return stored{res.RunID, res.Duplicate, len(files), rep.skipped, res.Total, res.Failed, res.InfraExcluded}, nil
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// gitTree returns the tree of commit sha, or "" if the current directory is
// not a clone that has it. It asks for sha instead of HEAD, because the
// directory can belong to other code than the reports.
func gitTree(ctx context.Context, sha string) string {
	if !commitID.MatchString(sha) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// In container jobs the checkout often belongs to another user, which git
	// refuses. This command only reads one object, so that is safe here.
	cmd := exec.CommandContext(ctx, "git", "-c", "safe.directory=*", "cat-file", "commit", sha)
	// A partial clone would download the commit.
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	tree, ok := strings.CutPrefix(line, "tree ")
	if !ok || !api.ValidTree(tree) {
		return ""
	}
	return tree
}

func (a *app) reportStored(f *uploadFlags, s stored) error {
	if *f.runIDFile != "" {
		if err := os.WriteFile(*f.runIDFile, []byte(strconv.FormatInt(s.runID, 10)+"\n"), 0o644); err != nil {
			return fmt.Errorf("write run ID: %w", err)
		}
	}
	if s.duplicate {
		fmt.Fprintf(a.stdout, "run %d already ingested; nothing changed\n", s.runID)
		return nil
	}
	fmt.Fprintf(a.stdout, "ingested run %d: %d files, %d tests, %d failed", s.runID, s.files-s.skipped, s.total, s.failed)
	if s.skipped > 0 {
		fmt.Fprintf(a.stdout, "; %d unreadable files skipped", s.skipped)
	}
	fmt.Fprintln(a.stdout)
	if s.infraExcluded {
		a.log.Warn("80% or more of the tests failed; run marked as an infrastructure failure and excluded from scoring", "run", s.runID)
	}
	return nil
}

func (a *app) ingest(ctx context.Context, args []string) error {
	fs := a.newFlagSet("ingest", `ingest -suite NAME [flags] FILE|DIR|GLOB...

Parses JUnit XML reports from one CI run and appends them to the database,
or uploads them to a flaketrap server with -server. Directories are
searched for *.xml files; globs may use ** and should be quoted. On GitHub
Actions, GitLab CI, Buildkite and CircleCI the repository, SHA, branch,
pull or merge request, run and job are read from the environment (plus the
attempt where the CI has one, and the commit time on GitLab); flags
override them. Uploading the same run twice is a no-op.`)
	f := a.addUploadFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := a.parseUploadFlags("ingest", f)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usagef("ingest: no report files given")
	}
	files, err := expand(fs.Args())
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	var (
		results []junit.Result
		skipped int
	)
	if *f.server == "" {
		if results, skipped, err = a.parseFiles(files, m.opt); err != nil {
			return fmt.Errorf("ingest: %w", err)
		}
	}
	s, err := a.storeRun(ctx, f, m, reports{files: files, results: results, skipped: skipped})
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	return a.reportStored(f, s)
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("hash report: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash report %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}
