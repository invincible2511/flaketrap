// Package owners reads CODEOWNERS files of GitHub and GitLab.
package owners

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// maxBytes is GitHub's limit for the file.
const maxBytes = 3 << 20

// Rules say who owns which file.
type Rules struct {
	// sections has one entry on GitHub. On GitLab every section names owners
	// of its own.
	sections []*section
}

type section struct {
	name  string
	rules []rule
}

type rule struct {
	path    *regexp.Regexp
	owners  []string
	exclude bool
}

// Load reads the CODEOWNERS file of the repository at root. It returns nil
// if there is none. gitlab says which of the two hosts the repository is on;
// they look in other places and read patterns differently.
func Load(root string, gitlab bool) (*Rules, error) {
	places := []string{".github", ".", "docs", ".gitlab"}
	if gitlab {
		places = []string{".", "docs", ".gitlab"}
	}
	for _, dir := range places {
		f, err := os.Open(filepath.Join(root, dir, "CODEOWNERS"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("owners: %w", err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if err != nil {
			return nil, fmt.Errorf("owners: %w", err)
		}
		if len(b) > maxBytes {
			return nil, fmt.Errorf("owners: %s is larger than 3 MB", f.Name())
		}
		return Parse(b, gitlab || dir == ".gitlab"), nil
	}
	return nil, nil
}

// header is a GitLab section: [Name], ^[Optional] or [Name][2], with default
// owners after it.
var header = regexp.MustCompile(`^\^?\[([^\]]+)\](?:\[\d+\])?(?:\s+(.*))?$`)

// Parse reads the contents of a CODEOWNERS file. Lines that the host would
// ignore are ignored here too.
func Parse(b []byte, gitlab bool) *Rules {
	var lines []string
	for l := range bytes.Lines(bytes.TrimPrefix(b, []byte("\ufeff"))) {
		if s := strings.TrimSpace(string(l)); s != "" && s[0] != '#' {
			lines = append(lines, s)
			// Only GitLab has sections.
			gitlab = gitlab || header.MatchString(s)
		}
	}
	current := &section{}
	r := &Rules{sections: []*section{current}}
	var defaults []string
	for _, l := range lines {
		if m := header.FindStringSubmatch(l); gitlab && m != nil {
			defaults, _ = ownersIn(strings.Fields(m[2]))
			current = r.section(m[1])
			continue
		}
		pattern, rest := cutPattern(l)
		owners, valid := ownersIn(strings.Fields(rest))
		if !valid && !gitlab {
			continue
		}
		var ru rule
		if gitlab {
			if len(owners) == 0 {
				owners = defaults
			}
			pattern, ru.exclude = strings.CutPrefix(pattern, "!")
			ru.path = gitlabPattern(pattern)
		} else {
			ru.path = githubPattern(pattern)
		}
		if ru.path == nil {
			continue
		}
		ru.owners = owners
		current.rules = append(current.rules, ru)
	}
	return r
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

// Of returns the owners of the file at path, which uses slashes and is
// relative to the root of the repository.
func (r *Rules) Of(path string) []string {
	var out []string
	for _, s := range r.sections {
		for _, o := range s.of(path) {
			if !slices.Contains(out, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

// of returns the owners in the last rule that matches.
func (s *section) of(path string) []string {
	var out []string
	for _, r := range s.rules {
		if !r.path.MatchString(path) {
			continue
		}
		if r.exclude {
			return nil
		}
		out = r.owners
	}
	return out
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
func githubPattern(p string) *regexp.Regexp {
	if strings.HasPrefix(p, "!") || strings.ContainsAny(p, "[]") || p == "/" {
		return nil
	}
	// A slash before the end ties the pattern to the root.
	if !strings.Contains(strings.TrimSuffix(p, "/"), "/") {
		p = "/**/" + p
	}
	below := ""
	switch {
	case strings.HasSuffix(p, "/"):
		p += "**"
	case !strings.HasSuffix(p, "/*") || strings.HasSuffix(p, "/**/*"):
		// The pattern can name a directory.
		below = `(/.*)?`
	}
	return compile(p, below)
}

// gitlabPattern matches files only; a directory has to end in a slash.
func gitlabPattern(p string) *regexp.Regexp {
	if !strings.HasPrefix(p, "/") {
		p = "/**/" + p
	}
	if strings.HasSuffix(p, "/") {
		p += "**"
	}
	return compile(p, "")
}

// compile translates a pattern from the root and appends a regexp to it.
func compile(p, end string) *regexp.Regexp {
	p = strings.TrimLeft(p, "/")
	var b strings.Builder
	b.WriteString(`^`)
	for i := 0; i < len(p); i++ {
		rest := p[i:]
		switch {
		case (i == 0 || p[i-1] == '/') && strings.HasPrefix(rest, "**/"):
			b.WriteString(`(.*/)?`)
			i += 2
		case (i == 0 || p[i-1] == '/') && rest == "**":
			b.WriteString(`.+`)
			i++
		case p[i] == '*':
			b.WriteString(`[^/]*`)
		case p[i] == '?':
			b.WriteString(`[^/]`)
		case p[i] == '\\' && i+1 < len(p):
			i++
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	re, err := regexp.Compile(b.String() + end + `$`)
	if err != nil {
		return nil
	}
	return re
}
