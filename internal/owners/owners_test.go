package owners

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func check(t *testing.T, r *Rules, want map[string]string) {
	t.Helper()
	for path, w := range want {
		if got := strings.Join(r.Of(path), " "); got != w {
			t.Errorf("%s: owners %q, want %q", path, got, w)
		}
	}
}

// The first patterns are the examples in GitHub's documentation.
func TestGitHub(t *testing.T) {
	r := Parse([]byte("\ufeff"+`# comment
*       @global-owner1 @global-owner2
*.js    @js-owner #This is an inline comment.
*.go docs@example.com
*.txt @octo-org/octocats
/build/logs/ @doctocat
docs/* docs@example.com
apps/ @octocat
/docs/ @doctocat
/scripts/ @doctocat @octocat
**/logs @octologs
/apps/github
/exact/dir @dir
with\ space.md @space
a/**/z.py @deep
!negated.js @x
[id].js @x
broken.js not-an-owner
/one/file?.c @q
`), GitHub)
	check(t, r, map[string]string{
		"README":               "@global-owner1 @global-owner2",
		"a/b/c.js":             "@js-owner",
		"x.go":                 "docs@example.com",
		"deep/er/x.txt":        "@octo-org/octocats",
		"build/logs/a/b":       "@octologs",
		"other/build/x":        "@global-owner1 @global-owner2",
		"docs/a.md":            "@doctocat",
		"sub/docs/a.md":        "@global-owner1 @global-owner2",
		"x/apps/y/z":           "@octocat",
		"apps/github/a":        "",
		"apps/github":          "",
		"exact/dir/a/b.c":      "@dir",
		"exact/dirt/b.c":       "@global-owner1 @global-owner2",
		"sub/exact/dir/a":      "@global-owner1 @global-owner2",
		"x/with space.md":      "@space",
		"a/z.py":               "@deep",
		"a/b/c/z.py":           "@deep",
		"negated.js":           "@js-owner",
		"id.js":                "@js-owner",
		"broken.js":            "@js-owner",
		"one/file1.c":          "@q",
		"one/file12.c":         "@global-owner1 @global-owner2",
		"deep/logs":            "@octologs",
		"tests/büro/file.html": "@global-owner1 @global-owner2",
	})
	check(t, Parse([]byte("docs/* @d\n/* @root\nbüro/ @b\n"), GitHub), map[string]string{
		"docs/a.md": "@d", "docs/deep/a.md": "", "a.md": "@root", "b/a.md": "", "büro/x": "@b",
	})
}

func TestGitLab(t *testing.T) {
	r := Parse([]byte(`* @default
README.md @readme
/docs @not-a-directory
internal/README.md @internal

[Database][2] @dba @dba2
model/db/
config/db/database-setup.md @docs-team

^[Documentation]
*.md @docs
!CHANGELOG.md
!HISTORY.md
CHANGELOG.md @never

[DATABASE] @other
sql/ 
/raw/** @raw
/app/[a-c]*/x[!0-9].tsx @web
/\[id]/page.tsx @id

[id]/page.tsx @web
after/ 
^[broken @x
`), GitLab)
	check(t, r, map[string]string{
		"main.go":                     "@default",
		"x/y/README.md":               "@readme @docs",
		"docs/a.txt":                  "@default",
		"x/internal/README.md":        "@internal @docs",
		"model/db/a.rb":               "@default @dba @dba2",
		"config/db/database-setup.md": "@default @docs-team @docs",
		"CHANGELOG.md":                "@default @never",
		"HISTORY.md":                  "@default",
		"sql/a.sql":                   "@default @other",
		"raw/a":                       "@default @raw",
		"raw/a/b":                     "@default",
		"app/beta/xy.tsx":             "@default @web",
		"app/beta/x1.tsx":             "@default",
		"app/delta/xy.tsx":            "@default",
		"[id]/page.tsx":               "@default @id",
		"i/page.tsx":                  "@default",
		"after/a":                     "@default @web",
	})
}

func TestHost(t *testing.T) {
	file := []byte("internal/README.md @docs\n/docs @docs\n[Backend]\n*.go @go\n")
	for host, want := range map[Host]map[string]string{
		GitHub:  {"x/internal/README.md": "", "docs/a.md": "@docs"},
		GitLab:  {"x/internal/README.md": "@docs", "docs/a.md": ""},
		Unknown: {"x/internal/README.md": "@docs", "docs/a.md": ""},
	} {
		check(t, Parse(file, host), want)
	}
	check(t, Parse([]byte("/docs @docs\n[id].js @x\n"), Unknown), map[string]string{"docs/a.md": "@docs"})
}

// Every failed test asks for owners while its build waits.
func TestLargeFile(t *testing.T) {
	var b strings.Builder
	for i := range 60000 {
		fmt.Fprintf(&b, "/services/s%d/**/*_test.go @team%d\n", i, i)
	}
	b.WriteString(strings.Repeat("*", 1<<20) + "x @stars\n")
	start := time.Now()
	r := Parse([]byte(b.String()), GitHub)
	for range 20 {
		check(t, r, map[string]string{"services/s0/a/b/c_test.go": "@team0", "services/none/a_test.go": ""})
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestLoad(t *testing.T) {
	root := t.TempDir()
	if r, err := Load(root, GitHub); r != nil || err != nil {
		t.Fatalf("without a file: %v, %v", r, err)
	}
	put := func(dir, owner string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "CODEOWNERS"), []byte("* "+owner+"\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct {
		dir            string
		github, gitlab string
	}{
		{".gitlab", "", "@.gitlab"},
		{"docs", "@docs", "@docs"},
		{".", "@.", "@."},
		{".github", "@.github", "@."},
	} {
		put(s.dir, "@"+s.dir)
		for host, want := range map[Host]string{GitHub: s.github, GitLab: s.gitlab} {
			r, err := Load(root, host)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if r != nil {
				got = strings.Join(r.Of("a"), " ")
			}
			if got != want {
				t.Errorf("after %s, host %d: %q, want %q", s.dir, host, got, want)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".github", "CODEOWNERS"), make([]byte, maxBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, GitHub); err == nil {
		t.Error("read a file that is too large")
	}
}

func TestLoadOddPlaces(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".github"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "CODEOWNERS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r, err := Load(root, Unknown); r != nil || err != nil {
		t.Errorf("a file instead of a directory and the other way round: %v, %v", r, err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("* @a\n[S] @b\n/x/**/y?\\ z/ @c # d\n", "x/y", 2)
	f.Fuzz(func(_ *testing.T, file, path string, host int) {
		Parse([]byte(file), Host(host)).Of(path)
	})
}
