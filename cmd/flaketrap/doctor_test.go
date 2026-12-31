package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

func TestDoctorServer(t *testing.T) {
	e := newWrapperEnv(t)
	read, _, err := e.st.CreateToken(t.Context(), "me", store.ScopeRead, "", importNow)
	if err != nil {
		t.Fatal(err)
	}
	notOurs := httptest.NewServer(http.NotFoundHandler())
	defer notOurs.Close()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/quarantine" {
			fmt.Fprint(w, `{"tests":[]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer old.Close()
	for name, tt := range map[string]struct {
		server, token, repo string
		env                 map[string]string
		code                int
		want, not           []string
	}{
		"all is well": {server: e.url, token: e.ingest, repo: "acme/api",
			want: []string{"ingest token for acme/api", "suite api: 6 uploads", "No problems found"}},
		"read token":       {server: e.url, token: read, repo: "acme/api", want: []string{"read token", "it may not upload"}},
		"wrong token":      {server: e.url, token: "ft_s3cret", repo: "acme/api", code: 1, want: []string{"does not accept the token", "-repo acme/api"}},
		"other repository": {server: e.url, token: e.ingest, repo: "Acme/api", code: 1, want: []string{"for the repository acme/api, but this one is Acme/api"}},
		"nothing uploaded": {server: e.url, token: read, repo: "acme/web", code: 1, want: []string{"There are none", "import github"}},
		"no token":         {server: e.url, repo: "acme/api", code: 1, want: []string{"There is no token"}},
		"no token in a fork": {server: e.url, repo: "acme/api", env: map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_SHA": sha(1), "GITHUB_REF_NAME": "main"},
			code: 1, want: []string{"commit 0000000000", "branch main", "pull requests from forks"}},
		"no server":      {server: "http://127.0.0.1:1", token: "ft_s3cret", repo: "acme/api", code: 1, want: []string{"No connection", "/healthz"}},
		"another site":   {server: notOurs.URL, token: "ft_s3cret", repo: "acme/api", code: 1, want: []string{"not a flaketrap server"}},
		"old server":     {server: old.URL, token: "ft_s3cret", repo: "acme/api", want: []string{"older than v0.0.7"}},
		"not a URL":      {server: "flaketrap.example.com", token: "ft_s3cret", repo: "acme/api", code: 1, want: []string{"not a URL"}},
		"password in it": {server: "http://me:s3cret@127.0.0.1:1", token: "x", repo: "acme/api", code: 1, want: []string{"No connection"}},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"FLAKETRAP_TOKEN": tt.token}
			for k, v := range tt.env {
				env[k] = v
			}
			r := runCLI(t, env, "doctor", "-server", tt.server, "-repo", tt.repo, "-quarantine", "none.yaml")
			if r.code != tt.code {
				t.Errorf("exit %d, want %d", r.code, tt.code)
			}
			for _, w := range tt.want {
				if !strings.Contains(r.stdout, w) {
					t.Errorf("does not say %q", w)
				}
			}
			if strings.Contains(r.stdout+r.stderr, "s3cret") {
				t.Error("prints a secret")
			}
			if t.Failed() {
				t.Log(r.stdout, r.stderr)
			}
		})
	}
}

func TestDoctorUploads(t *testing.T) {
	db := filepath.Join(t.TempDir(), "f.db")
	r := runCLI(t, nil, "doctor", "-db", db, "-repo", "acme/api")
	if _, err := os.Stat(db); r.code != 0 || !strings.Contains(r.stdout, "does not exist yet") || !os.IsNotExist(err) {
		t.Fatalf("no database: %+v, %v", r, err)
	}
	st, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		var rs []junit.Result
		for n := range 12 {
			rs = append(rs, junit.Result{Key: fmt.Sprintf("c::at %d-%d", i, n), Classname: "c", Name: fmt.Sprintf("at %d-%d", i, n), Outcome: junit.Passed, Attempts: 1})
		}
		if _, err := st.Ingest(t.Context(), store.Run{Suite: "api", Branch: "develop", StartedAt: importNow.Add(time.Duration(i-10) * time.Hour), IdemKey: fmt.Sprint(i)}, rs); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	r = runCLI(t, nil, "doctor", "-db", db, "-repo", "acme/api")
	for _, want := range []string{"6 of them do not name the commit", "Branches: develop", "use -protected develop", "60 of 72 tests were in one upload only", "Found 3 problems"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("does not say %q", want)
		}
	}
	if r.code != 1 || t.Failed() {
		t.Error(r)
	}
}

func TestDoctorReports(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.xml", suiteXML(true))
	for name, tt := range map[string]struct {
		file, want string
		code       int
	}{
		"good":       {good, "1 report with 2 tests, 1 failed", 0},
		"coverage":   {write("coverage.xml", "<coverage/>"), "another kind of XML", 1},
		"cut off":    {write("half.xml", suiteXML(true)[:120]), "leaves half a report", 1},
		"empty":      {write("empty.xml", "<testsuites/>"), "without a single test", 1},
		"missing":    {filepath.Join(dir, "*.junit"), "no files match", 1},
		"jest":       {write("jest.xml", `<testsuites name="jest tests"><testsuite name="a"><testcase classname="a b" name="a b"/></testsuite></testsuites>`), "Jest leaves its own retries out", 0},
		"quarantine": {good, "expired and are not muted", 0},
		"typo":       {good, "Quarantine file", 1},
	} {
		t.Run(name, func(t *testing.T) {
			q := "none.yaml"
			switch name {
			case "quarantine":
				q = write("q.yaml", "version: 1\nsuite: api\ntests:\n  - key: a::b\n    expires: \"2026-01-01\"\n")
			case "typo":
				q = write("typo.yaml", "version: 1\ntest: []\n")
			}
			r := runCLI(t, nil, "doctor", "-db", filepath.Join(dir, "none.db"), "-repo", "acme/api", "-quarantine", q, tt.file)
			if r.code != tt.code || !strings.Contains(r.stdout, tt.want) {
				t.Errorf("exit %d, want %d and %q: %s", r.code, tt.code, tt.want, r.stdout)
			}
		})
	}
}
