package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/server"
	"github.com/invincible2511/flaketrap/internal/store"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

func TestIngestSendsOwners(t *testing.T) {
	repo := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n")
	write("store/a_test.go", "package store\n\nfunc TestLock(t *testing.T) {}\n")
	write("store/slow_test.go", "package store\n\nfunc TestSlow(t *testing.T) {}\n")
	write("api/a_test.go", "package api\n\nfunc TestGet(t *testing.T) {}\n")
	write(".github/CODEOWNERS", "* @everyone\n/store/ @acme/storage\nslow_test.go @me @you\n/api/\n")
	report := `<testsuite>
		<testcase classname="example.com/app/store" name="TestLock"><failure message="x">x</failure></testcase>
		<testcase classname="example.com/app/store" name="TestSlow"><failure message="x">x</failure></testcase>
		<testcase classname="example.com/app/store" name="TestGenerated"><failure message="x">x</failure></testcase>
		<testcase classname="example.com/app/api" name="TestGet"><failure message="x">x</failure></testcase>
		<testcase classname="example.com/app/api" name="TestPut"/>
	</testsuite>`
	xml := filepath.Join(t.TempDir(), "r.xml")
	if err := os.WriteFile(xml, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	// Any directory of the repository will do.
	t.Chdir(filepath.Join(repo, "api"))

	summary := func(t *testing.T, env map[string]string, flags ...string) string {
		t.Helper()
		id := filepath.Join(t.TempDir(), "id")
		if r := runCLI(t, env, append(append([]string{"ingest", "-suite", "api", "-run-id-file", id}, flags...), xml)...); r.code != exitOK {
			t.Fatalf("ingest: %+v", r)
		}
		r := runCLI(t, env, append([]string{"report", "-run-file", id}, flags...)...)
		if r.code != exitOK {
			t.Fatalf("report: %+v", r)
		}
		return r.stdout
	}
	check := func(t *testing.T, out string) {
		t.Helper()
		for test, owner := range map[string]string{
			"TestLock": ", owner @acme/storage", "TestSlow": ", owner @me @you", "TestGenerated": "", "TestGet": "",
		} {
			var line string
			for l := range strings.Lines(out) {
				if strings.Contains(l, "::"+test+" ") {
					line = l
				}
			}
			if line == "" || !strings.Contains(line, "attempts failed"+owner+":") {
				t.Errorf("%s: %q, want %q", test, line, owner)
			}
		}
	}
	t.Run("local", func(t *testing.T) { check(t, summary(t, nil, "-db", filepath.Join(t.TempDir(), "ft.db"))) })
	t.Run("server", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(ctx, testdb.New(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		token, _, err := st.CreateToken(ctx, "ci", store.ScopeIngest, "acme/app", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		srv, err := server.New(server.Config{Store: st})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		check(t, summary(t, map[string]string{"FLAKETRAP_TOKEN": token}, "-server", ts.URL))
	})
}
