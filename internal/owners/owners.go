// Package owners reads CODEOWNERS files of GitHub and GitLab.
package owners

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// maxBytes is GitHub's limit for the file.
const maxBytes = 3 << 20

// Host is where a repository lives. The hosts look for the file in other
// places and read patterns differently.
type Host int

// Unknown reads the file like GitHub, unless it has the sections of GitLab.
const (
	Unknown Host = iota
	GitHub
	GitLab
)

// Rules say who owns which file.
type Rules struct {
	// sections has one entry on GitHub. On GitLab every section names owners
	// of its own.
	sections []*section
}

type section struct {
	name string
	// rules start with the last one of the file, which goes before others.
	rules    []rule
	excludes [][]string
}

type rule struct {
	// path is the pattern, split at slashes. "**" stands for any number of
	// directories.
	path    []string
	owners  []string
	exclude bool
}

// Load reads the CODEOWNERS file of the repository at root. It returns nil
// if there is none.
func Load(root string, host Host) (*Rules, error) {
	places := []string{".github", ".", "docs", ".gitlab"}
	switch host {
	case GitHub:
		places = places[:3]
	case GitLab:
		places = places[1:]
	}
	for _, dir := range places {
		name := filepath.Join(root, dir, "CODEOWNERS")
		// Opening a pipe would wait for a writer.
		if fi, err := os.Stat(name); err != nil || !fi.Mode().IsRegular() {
			if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return nil, fmt.Errorf("owners: %w", err)
		}
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("owners: %w", err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if err != nil {
			return nil, fmt.Errorf("owners: %w", err)
		}
		if len(b) > maxBytes {
			return nil, fmt.Errorf("owners: %s is larger than 3 MB", name)
		}
		if dir == ".gitlab" {
			host = GitLab
		}
		return Parse(b, host), nil
	}
	return nil, nil
}

var (
	// header is a GitLab section: [Name], ^[Optional] or [Name][2], with
	// default owners after it. GitLab takes every line that starts like one
	// for a header, also [id]/page.tsx.
	header = regexp.MustCompile(`^\^?\[(.*?)\](?:\[[\s\d]*\])?([@\w.\-/\s]*)`)
	// strictHeader is a header without mistakes.
	strictHeader = regexp.MustCompile(`^\^?\[[^\]]+\](?:\[\d+\])?(?:\s+[@\w.\-/\s]+)?$`)
)

// Parse reads the contents of a CODEOWNERS file. Lines that the host would
// ignore are ignored here too.
func Parse(b []byte, host Host) *Rules {
	var lines []string
	for l := range bytes.Lines(bytes.TrimPrefix(b, []byte("\ufeff"))) {
		if s := strings.TrimSpace(string(l)); s != "" && s[0] != '#' {
			lines = append(lines, s)
			if host == Unknown && strictHeader.MatchString(s) {
				host = GitLab
			}
		}
	}
	current := &section{}
	r := &Rules{sections: []*section{current}}
	var defaults []string
	for _, l := range lines {
		if host == GitLab && (l[0] == '[' || strings.HasPrefix(l, "^[")) {
			if m := header.FindStringSubmatch(l); m != nil {
				defaults, _ = ownersIn(strings.Fields(m[2]))
				current = r.section(m[1])
			}
			continue
		}
		pattern, rest := cutPattern(l)
		owners, valid := ownersIn(strings.Fields(rest))
		ru := rule{owners: owners}
		if host == GitLab {
			if len(owners) == 0 {
				ru.owners = defaults
			}
			pattern, ru.exclude = strings.CutPrefix(pattern, "!")
			ru.path = gitlabPattern(pattern)
		} else if valid {
			ru.path = githubPattern(pattern)
		}
		if ru.path != nil {
			current.rules = append(current.rules, ru)
		}
	}
	for _, s := range r.sections {
		s.finish()
	}
	return r
}

// finish puts the last rule first and keeps only the last one of each
// pattern, so that one can also replace an exclusion.
func (s *section) finish() {
	seen := map[string]bool{}
	slices.Reverse(s.rules)
	s.rules = slices.DeleteFunc(s.rules, func(r rule) bool {
		key := strings.Join(r.path, "/")
		if seen[key] {
			return true
		}
		seen[key] = true
		if r.exclude {
			s.excludes = append(s.excludes, r.path)
		}
		return r.exclude
	})
}

// section returns the section called name, which can appear several times.
func (r *Rules) section(name string) *section {
	for _, s := range r.sections[1:] {
		if strings.EqualFold(s.name, name) {
			return s
		}
	}
	s := &section{name: name}
	r.sections = append(r.sections, s)
	return s
}

// Of returns the owners of the file name, which uses slashes and is
// relative to the root of the repository.
func (r *Rules) Of(name string) []string {
	var out []string
	parts := strings.Split(name, "/")
	for _, s := range r.sections {
		for _, o := range s.of(parts) {
			if !slices.Contains(out, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

// of returns the owners in the last rule of the file that matches.
func (s *section) of(name []string) []string {
	i := slices.IndexFunc(s.rules, func(r rule) bool { return match(r.path, name) })
	if i < 0 || slices.ContainsFunc(s.excludes, func(p []string) bool { return match(p, name) }) {
		return nil
	}
	return s.rules[i].owners
}

// ownersIn returns the owners before a comment. valid is false when
// something else is among them.
func ownersIn(words []string) (owners []string, valid bool) {
	valid = true
	for _, w := range words {
		if w[0] == '#' {
			break
		}
		if i := strings.IndexByte(w, '@'); i < 0 || i == len(w)-1 {
			valid = false
			continue
		}
		owners = append(owners, w)
	}
	return owners, valid
}

// cutPattern splits a line at the first space that is not escaped.
func cutPattern(l string) (pattern, rest string) {
	for i := 0; i < len(l); i++ {
		switch l[i] {
		case '\\':
			i++
		case ' ', '\t':
			return l[:i], l[i:]
		}
	}
	return l, ""
}

// githubPattern follows .gitignore, except that ! and [ ] have no meaning
// and make the line invalid.
func githubPattern(p string) []string {
	if strings.HasPrefix(p, "!") || strings.ContainsAny(p, "[]") || p == "/" {
		return nil
	}
	// A slash before the end ties the pattern to the root.
	if !strings.Contains(strings.TrimSuffix(p, "/"), "/") {
		p = "**/" + p
	}
	switch {
	case strings.HasSuffix(p, "/"):
		p += "**/*"
	case strings.HasSuffix(p, "/**"):
		p += "/*"
	case !strings.HasSuffix(p, "/*") || strings.HasSuffix(p, "/**/*"):
		// The pattern can name a directory.
		p += "/**"
	}
	return strings.Split(strings.TrimLeft(p, "/"), "/")
}

// gitlabPattern matches files only; a directory has to end in a slash.
func gitlabPattern(p string) []string {
	if !strings.HasPrefix(p, "/") {
		p = "**/" + p
	}
	if strings.HasSuffix(p, "/") {
		p += "**/*"
	}
	// GitLab matches with Ruby, which negates [ ] with ! too.
	parts := strings.Split(strings.ReplaceAll(strings.TrimLeft(p, "/"), "[!", "[^"), "/")
	if last := len(parts) - 1; parts[last] == "**" {
		parts[last] = "*"
	}
	return parts
}

// match reports whether name fits pattern. Both are split at slashes.
func match(pattern, name []string) bool {
	var p, n int
	// stars is the last ** so far, which covers the names up to from.
	stars, from := -1, 0
	for n < len(name) {
		if p < len(pattern) {
			if pattern[p] == "**" {
				stars, from = p, n
				p++
				continue
			}
			if ok, _ := path.Match(pattern[p], name[n]); ok {
				p, n = p+1, n+1
				continue
			}
		}
		if stars < 0 {
			return false
		}
		from++
		p, n = stars+1, from
	}
	for p < len(pattern) && pattern[p] == "**" {
		p++
	}
	return p == len(pattern)
}
