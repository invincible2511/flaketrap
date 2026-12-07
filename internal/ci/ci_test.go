package ci

import "testing"

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFromEnv(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want Meta
	}{
		{"not github", map[string]string{"GITHUB_SHA": "abc"}, Meta{}},
		{"push", map[string]string{
			"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "o/r", "GITHUB_SHA": "abc",
			"GITHUB_REF": "refs/heads/main", "GITHUB_REF_NAME": "main",
			"GITHUB_RUN_ID": "42", "GITHUB_JOB": "test", "GITHUB_RUN_ATTEMPT": "2",
		}, Meta{Repo: "o/r", SHA: "abc", Branch: "main", RunID: "42", Job: "test", Attempt: 2}},
		{"pull request", map[string]string{
			"GITHUB_ACTIONS": "true", "GITHUB_SHA": "def", "GITHUB_REF": "refs/pull/17/merge",
			"GITHUB_REF_NAME": "17/merge", "GITHUB_HEAD_REF": "feature/x", "GITHUB_RUN_ATTEMPT": "1",
		}, Meta{SHA: "def", Branch: "feature/x", PR: 17, Attempt: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FromEnv(env(tt.env)); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestMergePrefersExplicitValues(t *testing.T) {
	got := Meta{SHA: "flag", PR: 3}.Merge(Meta{SHA: "env", Branch: "main", PR: 9, Attempt: 2})
	want := Meta{SHA: "flag", Branch: "main", PR: 3, Attempt: 2}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
