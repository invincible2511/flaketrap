package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/invincible2511/flaketrap/internal/identity"
	"github.com/invincible2511/flaketrap/internal/junit"
)

// expand resolves files, directories (every *.xml below them) and glob
// patterns, including "**" for any number of directories. Patterns are
// expanded here because Windows shells and quoted arguments do not.
func expand(patterns []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, pat := range patterns {
		if strings.HasPrefix(pat, "-") {
			// Not echoed: it can be -token=SECRET.
			return nil, errors.New("a report path starts with -; put flags before the files, or write ./-name")
		}
		if !strings.ContainsAny(pat, "*?[") {
			info, err := os.Stat(pat)
			if err != nil {
				return nil, fmt.Errorf("report path: %w", err)
			}
			if !info.IsDir() {
				add(pat)
				continue
			}
			files, err := xmlFilesUnder(pat)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				add(f)
			}
			continue
		}
		matches, err := glob(pat)
		if err != nil {
			return nil, err
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("no files match %q", pat)
		}
		for _, m := range matches {
			add(m)
		}
	}
	return out, nil
}

func xmlFilesUnder(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".xml") {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	sort.Strings(out)
	return out, nil
}

func glob(pat string) ([]string, error) {
	if !strings.Contains(pat, "**") {
		m, err := filepath.Glob(pat)
		if err != nil {
			return nil, fmt.Errorf("bad pattern %q: %w", pat, err)
		}
		return m, nil
	}
	slash := filepath.ToSlash(pat)
	root := "."
	if i := strings.IndexAny(slash, "*?["); i > 0 {
		if j := strings.LastIndex(slash[:i], "/"); j >= 0 {
			root = slash[:j]
			if root == "" {
				root = "/"
			}
		}
	}
	re, err := globRegexp(slash)
	if err != nil {
		return nil, fmt.Errorf("bad pattern %q: %w", pat, err)
	}
	if _, err := os.Stat(filepath.FromSlash(root)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	err = filepath.WalkDir(filepath.FromSlash(root), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && re.MatchString(filepath.ToSlash(p)) {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	sort.Strings(out)
	return out, nil
}

// globRegexp translates a slash-separated glob with "**" into a regexp.
func globRegexp(pat string) (*regexp.Regexp, error) {
	pat = strings.TrimPrefix(pat, "./")
	var b strings.Builder
	b.WriteString(`^(\./)?`)
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				i++
				if i+1 < len(pat) && pat[i+1] == '/' {
					i++
					b.WriteString(`(.*/)?`)
				} else {
					b.WriteString(`.*`)
				}
			} else {
				b.WriteString(`[^/]*`)
			}
		case '?':
			b.WriteString(`[^/]`)
		case '[':
			j := strings.IndexByte(pat[i:], ']')
			if j < 0 {
				return nil, fmt.Errorf("unclosed [")
			}
			b.WriteString(pat[i : i+j+1])
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`$`)
	return regexp.Compile(b.String())
}

// parseOptions builds parser options from the -strip and -redact flags.
func parseOptions(strip, redact []string) (junit.Options, error) {
	n, err := identity.New(append(append([]string{}, identity.DefaultStrip...), strip...))
	if err != nil {
		return junit.Options{}, usagef("-strip: %v", err)
	}
	r, err := junit.NewRedactor(redact)
	if err != nil {
		return junit.Options{}, usagef("-redact: %v", err)
	}
	return junit.Options{Normalizer: n, Redactor: r}, nil
}

// parseFiles parses every file and combines the results as one run. A file
// that cannot be parsed is logged and skipped, so one corrupt report does
// not discard the others; it is an error only when no file parses.
func (a *app) parseFiles(files []string, opt junit.Options) (results []junit.Result, skipped int, err error) {
	var all []junit.Result
	var firstErr error
	for _, f := range files {
		rs, err := parseFile(f, opt)
		if err != nil {
			a.log.Warn("skipping unreadable report", "err", err)
			skipped++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		all = append(all, rs...)
	}
	if firstErr != nil && skipped == len(files) {
		return nil, skipped, firstErr
	}
	return junit.Combine(all), skipped, nil
}

// parseReadable combines the results of the files that can be parsed.
func parseReadable(files []string, opt junit.Options) []junit.Result {
	var all []junit.Result
	for _, f := range files {
		if rs, err := parseFile(f, opt); err == nil {
			all = append(all, rs...)
		}
	}
	return junit.Combine(all)
}

func parseFile(path string, opt junit.Options) ([]junit.Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open report: %w", err)
	}
	defer f.Close()
	rs, err := junit.Parse(f, opt)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return rs, nil
}
