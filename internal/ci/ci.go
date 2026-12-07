// Package ci reads run metadata from CI environment variables.
package ci

import (
	"strconv"
	"strings"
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
}

// FromEnv detects GitHub Actions. Other CI systems pass flags instead.
func FromEnv(getenv func(string) string) Meta {
	if getenv("GITHUB_ACTIONS") != "true" {
		return Meta{}
	}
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

// Merge returns m with every zero field filled from fallback.
func (m Meta) Merge(fallback Meta) Meta {
	pick := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	m.Repo = pick(m.Repo, fallback.Repo)
	m.SHA = pick(m.SHA, fallback.SHA)
	m.Branch = pick(m.Branch, fallback.Branch)
	m.RunID = pick(m.RunID, fallback.RunID)
	m.Job = pick(m.Job, fallback.Job)
	if m.PR == 0 {
		m.PR = fallback.PR
	}
	if m.Attempt == 0 {
		m.Attempt = fallback.Attempt
	}
	return m
}
