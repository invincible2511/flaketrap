// Package source ties tests from a report to files of a git working tree.
package source

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Checkout describes the git working tree the tests ran in. Without it no
// test can be tied to a file.
type Checkout struct {
	// Root is the absolute path of the tree and Dir the directory the tests
	// ran in, relative to Root. Both use slashes.
	Root, Dir string
	// Files are the tracked files, relative to Root.
	Files []string
}

// Locator finds the files that tests are in.
type Locator struct {
	co        Checkout
	root, dir string
	byBase    map[string][]string
	// The rest is only for TestFiles. byStem holds the files that classes are
	// in, by name without extension, and goTests the Go tests by directory.
	byStem, goTests map[string][]string
	goFuncs         map[string]map[string]bool
	modules         []module
}

// NewLocator indexes the files of co.
func NewLocator(co Checkout) *Locator {
	l := &Locator{co: co, root: strings.TrimRight(cleanPath(co.Root), "/"), dir: co.Dir, byBase: map[string][]string{}}
	for _, f := range co.Files {
		l.byBase[path.Base(f)] = append(l.byBase[path.Base(f)], f)
	}
	return l
}

// sourceRef matches file.ext:12, file.cs:line 12 (.NET) and
// "file.py", line 12 (Python).
var sourceRef = regexp.MustCompile(`([^\s:()\[\]"'<>|]+\.[A-Za-z]\w{0,4})(?::line |:|", line )([0-9]{1,7})`)

// dependency matches paths of installed packages and toolchains, whose ends
// can look like files of the repository.
var dependency = regexp.MustCompile(`/(site-packages|dist-packages|node_modules|pkg/mod|hostedtoolcache|usr/lib|usr/local/lib|usr/local/go)/`)

// Failure returns the file and line of a test's failure. A line in the test's
// own file wins over one in a helper or in the code under test, because that
// is where a reader looks for the test.
func (l *Locator) Failure(reported, key, message string) (string, int, bool) {
	own, _ := l.resolve(reported, key)
	file, line, best := own, 1, -1
	for _, m := range sourceRef.FindAllStringSubmatch(message, 50) {
		n, _ := strconv.Atoi(m[2])
		f, sure := l.resolve(m[1], key)
		if f == "" || n == 0 || own != "" && f != own {
			continue
		}
		rank := 0
		if sure {
			rank += 2
		}
		if ownsTest(f, key) {
			rank++
		}
		if rank > best {
			file, line, best = f, n, rank
		}
	}
	return file, line, file != ""
}

// resolve maps a path from a report to the one tracked file it can mean,
// or "" when there is none or the choice is unclear: an annotation on the
// wrong file is worse than none. sure is false when the path lies outside
// the tree and only its end matches.
func (l *Locator) resolve(p, key string) (file string, sure bool) {
	if p == "" {
		return "", false
	}
	p = cleanPath(p)
	same := l.byBase[path.Base(p)]
	if strings.HasPrefix(p, "/") {
		if rel, ok := strings.CutPrefix(p, l.root+"/"); ok && l.root != "" {
			if slices.Contains(same, rel) {
				return rel, true
			}
			return "", false
		}
		if dependency.MatchString(p) {
			return "", false
		}
		// Another mount of the tree, such as a container. A bare file name
		// is too weak: a dependency's /x/index.js is not our index.js.
		best := ""
		for _, f := range same {
			if strings.Contains(f, "/") && strings.HasSuffix(p, "/"+f) && len(f) > len(best) {
				best = f
			}
		}
		return best, false
	}
	var match, owned []string
	for _, f := range same {
		if f == p || strings.HasSuffix(f, "/"+p) {
			match = append(match, f)
			if ownsTest(f, key) {
				owned = append(owned, f)
			}
		}
	}
	// Go and Java print bare names, which say nothing about the directory,
	// so there the test's package comes before the working directory.
	bare := !strings.Contains(p, "/")
	inDir := path.Join(l.dir, p)
	switch {
	case bare && len(owned) == 1:
		return owned[0], true
	case slices.Contains(match, inDir):
		return inDir, true
	case len(owned) == 1:
		return owned[0], true
	case len(match) == 1:
		return match[0], true
	}
	return "", false
}

// ownsTest reports whether the classname in key names file: its directory
// for Go packages, the file itself for Java and similar class names.
func ownsTest(file, key string) bool {
	class, _, ok := strings.Cut(key, "::")
	if !ok || class == "" {
		return false
	}
	if dir := path.Dir(file); dir != "." && strings.HasSuffix("/"+class, "/"+dir) {
		return true
	}
	class, _, _ = strings.Cut(strings.ReplaceAll(class, ".", "/"), "$")
	return strings.HasSuffix("/"+strings.TrimSuffix(file, path.Ext(file)), "/"+class)
}

// cleanPath uses slashes and drops a Windows drive letter.
func cleanPath(p string) string {
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, `\`, "/")
	if len(p) > 1 && p[1] == ':' {
		p = p[2:]
	}
	return path.Clean(p)
}
