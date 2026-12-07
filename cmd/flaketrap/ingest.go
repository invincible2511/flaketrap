package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/ci"
	"github.com/invincible2511/flaketrap/internal/store"
)

func (a *app) ingest(ctx context.Context, args []string) error {
	fs := a.newFlagSet("ingest", `ingest -suite NAME [flags] FILE|DIR|GLOB...

Parses JUnit XML reports from one CI run and appends them to the database.
Directories are searched for *.xml files; globs may use ** and should be
quoted. On GitHub Actions the repository, SHA, branch, pull request, run ID,
job and attempt are read from the environment; flags override them.
Uploading the same run twice is a no-op.`)
	var (
		db        = fs.String("db", envOr(a.getenv, "FLAKETRAP_DB", "flaketrap.db"), "SQLite database `path` (env FLAKETRAP_DB)")
		suite     = fs.String("suite", "", "test suite `name`, for example api (required)")
		variant   = fs.String("variant", "", "matrix `axis` such as linux or py3.12; scored separately")
		repo      = fs.String("repo", "", "repository `owner/name`")
		sha       = fs.String("sha", "", "commit `SHA` under test")
		branch    = fs.String("branch", "", "branch `name`")
		pr        = fs.Int("pr", 0, "pull request `number`; 0 for branch builds")
		runID     = fs.String("run-id", "", "CI run `ID`")
		job       = fs.String("job", "", "CI job `name`")
		attempt   = fs.Int("attempt", 0, "CI run attempt `number`")
		at        = fs.String("time", "", "run start `time` in RFC 3339 (default now)")
		commitAt  = fs.String("commit-time", "", "commit `time` in RFC 3339, used to order runs")
		cancelled = fs.Bool("cancelled", false, "the run was cancelled; it is stored but not scored")
		strip     listFlag
		redact    listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *suite == "" {
		return usagef("ingest: -suite is required")
	}
	if fs.NArg() == 0 {
		return usagef("ingest: no report files given")
	}
	started, err := parseTime("time", *at, a.now().UTC())
	if err != nil {
		return err
	}
	committed, err := parseTime("commit-time", *commitAt, time.Time{})
	if err != nil {
		return err
	}
	opt, err := parseOptions(strip, redact)
	if err != nil {
		return err
	}

	meta := ci.Meta{Repo: *repo, SHA: *sha, Branch: *branch, PR: *pr, RunID: *runID, Job: *job, Attempt: *attempt}.
		Merge(ci.FromEnv(a.getenv))
	files, err := expand(fs.Args())
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	results, skipped, err := a.parseFiles(files, opt)
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	key, err := idemKey(meta, *suite, *variant, files)
	if err != nil {
		return fmt.Errorf("ingest: %w", err)
	}

	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := st.Ingest(ctx, store.Run{
		Repo: meta.Repo, Suite: *suite, SHA: meta.SHA, Branch: meta.Branch, PR: meta.PR,
		CIRunID: meta.RunID, CIJob: meta.Job, CIAttempt: meta.Attempt, Variant: *variant,
		StartedAt: started, CommitTime: committed, Cancelled: *cancelled, IdemKey: key,
	}, results)
	if err != nil {
		return err
	}
	if res.Duplicate {
		fmt.Fprintf(a.stdout, "run %d already ingested; nothing changed\n", res.RunID)
		return nil
	}
	fmt.Fprintf(a.stdout, "ingested run %d: %d files, %d tests, %d failed", res.RunID, len(files)-skipped, res.Total, res.Failed)
	if skipped > 0 {
		fmt.Fprintf(a.stdout, "; %d unreadable files skipped", skipped)
	}
	fmt.Fprintln(a.stdout)
	if res.InfraExcluded {
		a.log.Warn("80% or more of the tests failed; run marked as an infrastructure failure and excluded from scoring", "run", res.RunID)
	}
	return nil
}

// idemKey identifies one upload: the same reports from the same CI run.
// The report contents are always part of it, because GITHUB_JOB is the
// YAML job id and is shared by every matrix leg and shard of that job.
func idemKey(m ci.Meta, suite, variant string, files []string) (string, error) {
	sums := make([]string, 0, len(files))
	for _, f := range files {
		sum, err := hashFile(f)
		if err != nil {
			return "", err
		}
		sums = append(sums, sum)
	}
	sort.Strings(sums)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%d\x1f%s\x1f%s\x1f%d\x1f%s",
		m.Repo, suite, variant, m.RunID, m.Job, m.Attempt, m.SHA, m.Branch, m.PR, strings.Join(sums, ","))
	return hex.EncodeToString(h.Sum(nil)), nil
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
