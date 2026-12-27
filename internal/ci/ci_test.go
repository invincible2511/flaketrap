package ci

import (
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFromEnv(t *testing.T) {
	commit := time.Date(2026, 12, 20, 8, 30, 0, 0, time.UTC)
	tests := []struct {
		name string
		env  map[string]string
		want Meta
	}{
		{"unknown CI", map[string]string{"GITHUB_SHA": "abc", "CI_COMMIT_SHA": "def"}, Meta{}},
		{"github push", map[string]string{
			"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "o/r", "GITHUB_SHA": "abc",
			"GITHUB_REF": "refs/heads/main", "GITHUB_REF_NAME": "main",
			"GITHUB_RUN_ID": "42", "GITHUB_JOB": "test", "GITHUB_RUN_ATTEMPT": "2",
		}, Meta{Repo: "o/r", SHA: "abc", Branch: "main", RunID: "42", Job: "test", Attempt: 2}},
		{"github pull request", map[string]string{
			"GITHUB_ACTIONS": "true", "GITHUB_SHA": "def", "GITHUB_REF": "refs/pull/17/merge",
			"GITHUB_REF_NAME": "17/merge", "GITHUB_HEAD_REF": "feature/x", "GITHUB_RUN_ATTEMPT": "1",
		}, Meta{SHA: "def", Branch: "feature/x", PR: 17, Attempt: 1}},
		{"gitlab branch", map[string]string{
			"GITLAB_CI": "true", "CI_PROJECT_PATH": "group/sub/app", "CI_COMMIT_SHA": "abc",
			"CI_COMMIT_BRANCH": "main", "CI_COMMIT_REF_NAME": "main", "CI_PIPELINE_ID": "900",
			"CI_JOB_NAME": "test 1/2", "CI_COMMIT_TIMESTAMP": "2026-12-20T09:30:00+01:00",
		}, Meta{Repo: "group/sub/app", SHA: "abc", Branch: "main", RunID: "900", Job: "test 1/2", CommitTime: commit}},
		{"gitlab merge request", map[string]string{
			"GITLAB_CI": "true", "CI_COMMIT_SHA": "def", "CI_COMMIT_REF_NAME": "feature/y",
			"CI_MERGE_REQUEST_SOURCE_BRANCH_NAME": "feature/y", "CI_MERGE_REQUEST_IID": "12",
			"CI_COMMIT_TIMESTAMP": "not a time", "CI_JOB_RETRY_COUNT": "1",
		}, Meta{SHA: "def", Branch: "feature/y", PR: 12, Attempt: 2}},
		{"gitlab tag", map[string]string{"GITLAB_CI": "true", "CI_COMMIT_REF_NAME": "v1.2.0"}, Meta{Branch: "v1.2.0"}},
		{"buildkite build without a commit", map[string]string{"BUILDKITE": "true", "BUILDKITE_COMMIT": "HEAD", "BUILDKITE_BRANCH": "main"},
			Meta{Branch: "main"}},
		{"buildkite branch", map[string]string{
			"BUILDKITE": "true", "BUILDKITE_REPO": "git@github.com:o/r.git", "BUILDKITE_COMMIT": "abc",
			"BUILDKITE_BRANCH": "main", "BUILDKITE_PULL_REQUEST": "false", "BUILDKITE_BUILD_ID": "uuid-1",
			"BUILDKITE_STEP_KEY": "unit", "BUILDKITE_LABEL": ":go: unit", "BUILDKITE_RETRY_COUNT": "0",
		}, Meta{Repo: "o/r", SHA: "abc", Branch: "main", RunID: "uuid-1", Job: "unit", Attempt: 1}},
		{"buildkite pull request retried", map[string]string{
			"BUILDKITE": "true", "BUILDKITE_REPO": "https://github.com/o/r.git", "BUILDKITE_BRANCH": "fix",
			"BUILDKITE_PULL_REQUEST": "88", "BUILDKITE_LABEL": ":go: unit", "BUILDKITE_RETRY_COUNT": "2",
		}, Meta{Repo: "o/r", Branch: "fix", PR: 88, Job: ":go: unit", Attempt: 3}},
		{"circleci branch", map[string]string{
			"CIRCLECI": "true", "CIRCLE_PROJECT_USERNAME": "o", "CIRCLE_PROJECT_REPONAME": "r",
			"CIRCLE_SHA1": "abc", "CIRCLE_BRANCH": "main", "CIRCLE_WORKFLOW_ID": "wf-1", "CIRCLE_JOB": "test",
		}, Meta{Repo: "o/r", SHA: "abc", Branch: "main", RunID: "wf-1", Job: "test"}},
		{"circleci pull request", map[string]string{
			"CIRCLECI": "true", "CIRCLE_BRANCH": "pull/5", "CIRCLE_PULL_REQUEST": "https://github.com/o/r/pull/5",
		}, Meta{Branch: "pull/5", PR: 5}},
		{"circleci fork", map[string]string{
			"CIRCLECI": "true", "CIRCLE_PR_NUMBER": "7", "CIRCLE_PULL_REQUEST": "https://github.com/o/r/pull/7",
		}, Meta{PR: 7}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FromEnv(env(tt.env)); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRepoFromURL(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:o/r.git":           "o/r",
		"https://github.com/o/r.git":       "o/r",
		"https://gitlab.com/group/sub/app": "group/sub/app",
		"ssh://git@github.com/o/r.git":     "o/r",
		"git@bitbucket.org:team/repo.git":  "team/repo",
		"o/r":                              "o/r",
		"https://u:p%zz@host/o/r.git":      "",
		"":                                 "",
	} {
		if got := repoFromURL(in); got != want {
			t.Errorf("repoFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMergePrefersExplicitValues(t *testing.T) {
	commit := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got := Meta{SHA: "flag", PR: 3}.Merge(Meta{SHA: "env", Branch: "main", PR: 9, Attempt: 2, CommitTime: commit})
	want := Meta{SHA: "flag", Branch: "main", PR: 3, Attempt: 2, CommitTime: commit}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
