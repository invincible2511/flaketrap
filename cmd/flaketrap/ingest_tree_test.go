package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestIngestReadsTheTreeOfTheCommit(t *testing.T) {
	dir := t.TempDir()
	repo, db := filepath.Join(dir, "repo"), filepath.Join(dir, "ft.db")
	git := func(args ...string) string {
		t.Helper()
		args = append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "change")
	change, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	git("reset", "-q", "--soft", base)
	git("commit", "-q", "-m", "squashed")
	squashed := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "later")
	if change == squashed {
		t.Fatal("the squashed commit is not a new one")
	}

	xml := filepath.Join(dir, "r.xml")
	if err := os.WriteFile(xml, []byte(`<testsuite><testcase classname="p" name="TestA"/></testsuite>`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	for _, sha := range []string{change, squashed, strings.Repeat("0", 40), "--help", "HEAD"} {
		if r := runCLI(t, nil, "ingest", "-db", db, "-suite", "api", "-sha="+sha, xml); r.code != exitOK {
			t.Fatalf("ingest %s: %+v", sha, r)
		}
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var got string
	if err := conn.QueryRow(`SELECT group_concat(tree, ',') FROM (SELECT tree FROM runs ORDER BY id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := tree + "," + tree + ",,,"; got != want {
		t.Errorf("trees = %q, want %q", got, want)
	}

	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	if got := gitTree(context.Background(), change); got != tree {
		t.Errorf("tree %q in a checkout of another user, want %q", got, tree)
	}
	t.Chdir(dir)
	if got := gitTree(context.Background(), change); got != "" {
		t.Errorf("tree %q outside the repository", got)
	}
}

func TestRunTakesTheCommitFromGit(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		args = append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "topic")
	write("a.txt", "a")
	git("add", ".")
	git("commit", "-q", "-m", "one")
	head := git("rev-parse", "HEAD")
	t.Chdir(repo)
	t.Setenv("FT_HELPER_EXIT", "0")
	t.Setenv("FT_HELPER_REPORT", "r.xml")
	n := 0
	stored := func(env map[string]string, args ...string) (sha, branch string) {
		t.Helper()
		n++
		db := filepath.Join(t.TempDir(), "f.db")
		// Other content, because a report as old as the last one is ignored.
		t.Setenv("FT_HELPER_XML", strings.Replace(xmlAllPass, "TestOK", "TestOK"+strings.Repeat("x", n), 1))
		args = append([]string{"run", "-db", db, "-suite", "api", "-junit", "*.xml", "-ingest"}, args...)
		if r := runCLI(t, env, append(args, "--", os.Args[0])...); r.code != exitOK || !strings.Contains(r.stdout, "ingested run 1") {
			t.Fatalf("run: %+v", r)
		}
		run := storedRuns(t, db)[0]
		return run.SHA, run.Branch
	}
	// The second run finds the report of the first one.
	for range 2 {
		if sha, branch := stored(nil); sha != head || branch != "topic" {
			t.Errorf("stored commit %q on %q, want %s on topic", sha, branch, head)
		}
	}
	// Another project inside the clone, which the clone ignores.
	inner := filepath.Join(repo, "inner")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	write(".git/info/exclude", "inner/\n")
	write("inner/main.go", "package main")
	t.Chdir(inner)
	if sha, branch := stored(nil); sha+branch != "" {
		t.Errorf("in a project that is not part of the clone: commit %q on %q", sha, branch)
	}
	t.Chdir(repo)
	write("pom.xml", "<project/>")
	for _, pattern := range []string{"r.xml", "*.xml"} {
		if sha, _ := stored(nil, "-junit", pattern); sha != "" {
			t.Errorf("with a new XML file that is no report, and -junit %s: commit %q", pattern, sha)
		}
	}
	if err := os.Remove(filepath.Join(repo, "pom.xml")); err != nil {
		t.Fatal(err)
	}
	if sha, _ := stored(nil, "-junit", filepath.Join(repo, "*.xml")); sha != git("rev-parse", "HEAD") {
		t.Errorf("with the whole path of the reports: commit %q", sha)
	}
	if sha, branch := stored(nil, "-branch", "other"); sha != "" || branch != "other" {
		t.Errorf("with -branch: commit %q on %q", sha, branch)
	}
	write("new.txt", "b")
	if sha, branch := stored(nil); sha+branch != "" {
		t.Errorf("with a new file: commit %q on %q", sha, branch)
	}
	git("add", ".")
	git("commit", "-q", "-m", "two")
	write("a.txt", "changed")
	if sha, _ := stored(nil); sha != "" {
		t.Errorf("with a changed file: commit %q", sha)
	}
	git("checkout", "-q", "--", ".")
	git("checkout", "-q", "--detach")
	if sha, branch := stored(nil); sha != git("rev-parse", "HEAD") || branch != "" {
		t.Errorf("without a branch: commit %q on %q", sha, branch)
	}
}
