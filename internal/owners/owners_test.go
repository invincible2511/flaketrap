package owners

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
`), false)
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
	check(t, Parse([]byte("docs/* @d\n/* @root\nbüro/ @b\n"), false), map[string]string{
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
CHANGELOG.md @never

[DATABASE] @other
sql/ 
[id]/page.tsx @web
`), true)
	check(t, r, map[string]string{
		"main.go":                     "@default",
		"x/y/README.md":               "@readme @docs",
		"docs/a.txt":                  "@default",
		"x/internal/README.md":        "@internal @docs",
		"model/db/a.rb":               "@default @dba @dba2",
		"config/db/database-setup.md": "@default @docs-team @docs",
		"CHANGELOG.md":                "@default",
		"sql/a.sql":                   "@default @other",
		"app/[id]/page.tsx":           "@default @web",
	})
	// A section shows that the file is for GitLab.
	check(t, Parse([]byte("[Docs]\ninternal/README.md @docs\n"), false), map[string]string{"x/internal/README.md": "@docs"})
}

func TestLoad(t *testing.T) {
	root := t.TempDir()
	if r, err := Load(root, false); r != nil || err != nil {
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
		{".gitlab", "@.gitlab", "@.gitlab"},
		{"docs", "@docs", "@docs"},
		{".", "@.", "@."},
		{".github", "@.github", "@."},
	} {
		put(s.dir, "@"+s.dir)
		for gitlab, want := range map[bool]string{false: s.github, true: s.gitlab} {
			r, err := Load(root, gitlab)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(r.Of("a"), " "); got != want {
				t.Errorf("after %s, gitlab %t: %q, want %q", s.dir, gitlab, got, want)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".github", "CODEOWNERS"), make([]byte, maxBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, false); err == nil {
		t.Error("read a file that is too large")
	}
}

func FuzzParse(f *testing.F) {
	f.Add("* @a\n[S] @b\n/x/**/y?\\ z/ @c # d\n", "x/y", true)
	f.Fuzz(func(_ *testing.T, file, path string, gitlab bool) {
		Parse([]byte(file), gitlab).Of(path)
	})
}
