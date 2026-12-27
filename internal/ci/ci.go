// Package ci reads run metadata from CI environment variables.
package ci

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Meta describes the CI run that produced a set of reports.
type Meta struct {
	Repo    string
	SHA     string
	Branch  string
	PR      int
	RunID   string
	Job     string
	Attempt int
	// CommitTime orders runs on a branch; only some CI systems expose it.
	CommitTime time.Time
}

// FromEnv detects GitHub Actions, GitLab CI, Buildkite and CircleCI. On
// any other CI it returns the zero Meta and flags supply the values.
func FromEnv(getenv func(string) string) Meta {
	switch {
	case getenv("GITHUB_ACTIONS") == "true":
		return github(getenv)
	case getenv("GITLAB_CI") == "true":
		return gitlab(getenv)
	case getenv("BUILDKITE") == "true":
		return buildkite(getenv)
	case getenv("CIRCLECI") == "true":
		return circleci(getenv)
	}
	return Meta{}
}

func github(getenv func(string) string) Meta {
	m := Meta{
		Repo:   getenv("GITHUB_REPOSITORY"),
		SHA:    getenv("GITHUB_SHA"),
		Branch: getenv("GITHUB_REF_NAME"),
		RunID:  getenv("GITHUB_RUN_ID"),
		Job:    getenv("GITHUB_JOB"),
	}
	m.Attempt, _ = strconv.Atoi(getenv("GITHUB_RUN_ATTEMPT"))
	// On pull_request events GITHUB_REF is refs/pull/<n>/merge and
	// GITHUB_REF_NAME is "<n>/merge"; the branch is in GITHUB_HEAD_REF.
	if rest, ok := strings.CutPrefix(getenv("GITHUB_REF"), "refs/pull/"); ok {
		num, _, _ := strings.Cut(rest, "/")
		m.PR, _ = strconv.Atoi(num)
		if head := getenv("GITHUB_HEAD_REF"); head != "" {
			m.Branch = head
		}
	}
	return m
}

// gitlab reads GitLab CI. A merge request pipeline counts as a pull
// request. CI_JOB_RETRY_COUNT exists from GitLab 19.3 and starts at 0;
// before that, retries of a job are told apart by their report contents.
func gitlab(getenv func(string) string) Meta {
	m := Meta{
		Repo:   getenv("CI_PROJECT_PATH"),
		SHA:    getenv("CI_COMMIT_SHA"),
		Branch: first(getenv("CI_MERGE_REQUEST_SOURCE_BRANCH_NAME"), getenv("CI_COMMIT_BRANCH"), getenv("CI_COMMIT_REF_NAME")),
		RunID:  getenv("CI_PIPELINE_ID"),
		Job:    getenv("CI_JOB_NAME"),
	}
	m.PR, _ = strconv.Atoi(getenv("CI_MERGE_REQUEST_IID"))
	if n, err := strconv.Atoi(getenv("CI_JOB_RETRY_COUNT")); err == nil {
		m.Attempt = n + 1
	}
	if t, err := time.Parse(time.RFC3339, getenv("CI_COMMIT_TIMESTAMP")); err == nil {
		m.CommitTime = t.UTC()
	}
	return m
}

// buildkite reads Buildkite. BUILDKITE_PULL_REQUEST is "false" outside pull
// requests, and the retry count starts at 0, so attempt is one more.
func buildkite(getenv func(string) string) Meta {
	m := Meta{
		Repo:   repoFromURL(getenv("BUILDKITE_REPO")),
		SHA:    getenv("BUILDKITE_COMMIT"),
		Branch: getenv("BUILDKITE_BRANCH"),
		RunID:  getenv("BUILDKITE_BUILD_ID"),
		Job:    first(getenv("BUILDKITE_STEP_KEY"), getenv("BUILDKITE_LABEL")),
	}
	// Builds started without a commit say HEAD. Taken as a SHA it would
	// make different commits look like one, and a fix look like a flake.
	if m.SHA == "HEAD" {
		m.SHA = ""
	}
	m.PR, _ = strconv.Atoi(getenv("BUILDKITE_PULL_REQUEST"))
	if n, err := strconv.Atoi(getenv("BUILDKITE_RETRY_COUNT")); err == nil {
		m.Attempt = n + 1
	}
	return m
}

// circleci reads CircleCI. The pull request number is the last segment of
// CIRCLE_PULL_REQUEST; CIRCLE_PR_NUMBER is set only for forks.
func circleci(getenv func(string) string) Meta {
	m := Meta{
		SHA:    getenv("CIRCLE_SHA1"),
		Branch: getenv("CIRCLE_BRANCH"),
		RunID:  getenv("CIRCLE_WORKFLOW_ID"),
		Job:    getenv("CIRCLE_JOB"),
	}
	if user, name := getenv("CIRCLE_PROJECT_USERNAME"), getenv("CIRCLE_PROJECT_REPONAME"); user != "" && name != "" {
		m.Repo = user + "/" + name
	}
	m.PR, _ = strconv.Atoi(first(getenv("CIRCLE_PR_NUMBER"), path.Base(getenv("CIRCLE_PULL_REQUEST"))))
	return m
}

// repoFromURL turns git@host:owner/name.git or https://host/owner/name.git
// into owner/name. A URL it cannot read gives "", because it may hold
// credentials; anything else is returned unchanged.
func repoFromURL(raw string) string {
	s := strings.TrimSuffix(strings.TrimSpace(raw), ".git")
	if _, rest, ok := strings.Cut(s, "@"); ok && !strings.Contains(s, "://") {
		if _, p, ok := strings.Cut(rest, ":"); ok {
			return strings.Trim(p, "/")
		}
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.Trim(u.Path, "/")
	}
	if strings.Contains(s, "://") {
		return ""
	}
	return s
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Merge returns m with every zero field filled from fallback.
func (m Meta) Merge(fallback Meta) Meta {
	m.Repo = first(m.Repo, fallback.Repo)
	m.SHA = first(m.SHA, fallback.SHA)
	m.Branch = first(m.Branch, fallback.Branch)
	m.RunID = first(m.RunID, fallback.RunID)
	m.Job = first(m.Job, fallback.Job)
	if m.PR == 0 {
		m.PR = fallback.PR
	}
	if m.Attempt == 0 {
		m.Attempt = fallback.Attempt
	}
	if m.CommitTime.IsZero() {
		m.CommitTime = fallback.CommitTime
	}
	return m
}
