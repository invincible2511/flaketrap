package source

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// module is a Go module of the working tree.
type module struct{ path, dir string }

// classExts are the extensions of files that a class name can point to.
var classExts = []string{".java", ".kt", ".groovy", ".scala", ".py", ".cs", ".fs", ".vb"}

func (l *Locator) index() {
	if l.byStem != nil {
		return
	}
	l.byStem, l.goTests, l.goFuncs = map[string][]string{}, map[string][]string{}, map[string]map[string]bool{}
	for _, f := range l.co.Files {
		if strings.HasSuffix(f, "_test.go") {
			l.goTests[path.Dir(f)] = append(l.goTests[path.Dir(f)], f)
		}
		if ext := path.Ext(f); slices.Contains(classExts, ext) {
			stem := strings.TrimSuffix(path.Base(f), ext)
			l.byStem[stem] = append(l.byStem[stem], f)
		}
	}
	for _, f := range l.byBase["go.mod"] {
		if m := moduleLine.FindSubmatch(l.read(f)); m != nil {
			l.modules = append(l.modules, module{string(m[1]), path.Dir(f)})
		}
	}
}

// read returns the contents of a tracked file, or nothing if it is missing.
func (l *Locator) read(f string) []byte {
	b, _ := os.ReadFile(filepath.Join(filepath.FromSlash(l.co.Root), filepath.FromSlash(f)))
	return b
}

var (
	goFunc     = regexp.MustCompile(`(?m)^func (\w+)\(`)
	moduleLine = regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)`)
	identifier = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)
)

// TestFiles returns the tracked files that can hold a test: the one its
// report names, or else those that fit its classname. Several files mean
// that the report does not say which one it is.
func (l *Locator) TestFiles(reported, classname, name string) []string {
	l.index()
	// Some runners write the path of the file as the classname.
	for _, p := range []string{reported, classname} {
		if p == "" {
			continue
		}
		if f, _ := l.resolve(p, classname+"::"); f != "" {
			return []string{f}
		}
		p = cleanPath(p)
		if fs := l.ending(l.byBase[path.Base(p)], p); len(fs) > 0 {
			return fs
		}
	}
	if fs := l.goFiles(classname, name); len(fs) > 0 {
		return fs
	}
	return l.classFiles(classname)
}

// goFiles returns the test files of a Go package, or only the one that has
// the test if it can be told.
func (l *Locator) goFiles(pkg, test string) []string {
	var (
		best string
		dirs []string
	)
	for _, m := range l.modules {
		rel, ok := strings.CutPrefix(pkg, m.path)
		if !ok || rel != "" && rel[0] != '/' || len(m.path) < len(best) {
			continue
		}
		if len(m.path) > len(best) {
			best, dirs = m.path, nil
		}
		dirs = append(dirs, path.Join(m.dir, rel))
	}
	if len(dirs) == 0 {
		return nil
	}
	var files, has []string
	test, _, _ = strings.Cut(test, "/")
	for _, dir := range dirs {
		for _, f := range l.goTests[dir] {
			files = append(files, f)
			if l.funcs(f)[test] {
				has = append(has, f)
			}
		}
	}
	if len(has) > 0 {
		return has
	}
	return files
}

// funcs returns the names of the functions in a Go file.
func (l *Locator) funcs(f string) map[string]bool {
	names, ok := l.goFuncs[f]
	if !ok {
		names = map[string]bool{}
		for _, m := range goFunc.FindAllSubmatch(l.read(f), -1) {
			names[string(m[1])] = true
		}
		l.goFuncs[f] = names
	}
	return names
}

// classFiles returns the files of a Java, Kotlin, .NET or Python class.
func (l *Locator) classFiles(class string) []string {
	// Nested classes: a.B$C in Java, a.B+C in .NET.
	if i := strings.IndexAny(class, "$+"); i > 0 {
		class = class[:i]
	}
	parts := strings.Split(class, ".")
	if slices.ContainsFunc(parts, func(p string) bool { return !identifier.MatchString(p) }) {
		return nil
	}
	last := parts[len(parts)-1]
	ext := func(files []string, exts ...string) []string {
		return slices.DeleteFunc(slices.Clone(files), func(f string) bool { return !slices.Contains(exts, path.Ext(f)) })
	}
	if fs := l.ending(ext(l.byStem[last], ".java", ".kt", ".groovy", ".scala"), strings.Join(parts, "/")); len(fs) > 0 {
		return fs
	}
	// pytest appends the classes in a module to its name.
	for n := len(parts); n > 0; n-- {
		if n < len(parts) && !strings.Contains(parts[n-1], "test") {
			continue
		}
		if fs := l.ending(ext(l.byStem[parts[n-1]], ".py"), strings.Join(parts[:n], "/")); len(fs) > 0 {
			return fs
		}
	}
	// In these languages the directory does not have to follow the name.
	return l.nearest(ext(l.byStem[last], ".kt", ".cs", ".fs", ".vb"))
}

// ending returns the files whose path, with or without extension, ends in p.
func (l *Locator) ending(files []string, p string) []string {
	var out []string
	for _, f := range files {
		if g := "/" + f; strings.HasSuffix(g, "/"+p) || strings.HasSuffix(strings.TrimSuffix(g, path.Ext(g)), "/"+p) {
			out = append(out, f)
		}
	}
	return l.nearest(out)
}

// nearest prefers the files below the directory the tests ran in.
func (l *Locator) nearest(files []string) []string {
	dir := strings.TrimSuffix(l.dir, "/") + "/"
	if near := slices.DeleteFunc(slices.Clone(files), func(f string) bool { return !strings.HasPrefix(f, dir) }); len(near) > 0 {
		return near
	}
	return files
}
