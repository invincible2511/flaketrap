package source

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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

// maxSource bounds what is read of a source file.
const maxSource = 1 << 20

// read returns the contents of a tracked file, or nothing if it is missing.
// The repository may track a link to a device or a pipe, which never ends.
func (l *Locator) read(f string) []byte {
	name := filepath.Join(filepath.FromSlash(l.co.Root), filepath.FromSlash(f))
	if fi, err := os.Lstat(name); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	in, err := os.Open(name)
	if err != nil {
		return nil
	}
	defer in.Close()
	b, _ := io.ReadAll(io.LimitReader(in, maxSource))
	return b
}

var (
	goFunc     = regexp.MustCompile(`(?m)^func (\w+)\(`)
	moduleLine = regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)`)
	identifier = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)
	// scopeLine is the package or namespace of a class. An F# module takes
	// the place of the class.
	scopeLine = regexp.MustCompile(`(?mi)^[\x{feff} \t]*(?:package|namespace|module)[ \t]+([\p{L}\p{N}_.` + "`" + `]+)[ \t]*[;{]?[ \t]*(?:=|//.*)?\r?$`)
)

// TestFiles returns the tracked files that can hold a test: those that fit
// the path in its report, or else its classname. Several files mean that the
// report does not say which one it is.
func (l *Locator) TestFiles(reported, classname, name string) []string {
	l.index()
	// Some runners write the path of the file as the classname.
	for _, p := range []string{reported, classname} {
		if fs := l.pathFiles(p, classname); len(fs) > 0 {
			return fs
		}
	}
	if fs := l.goFiles(classname, name); len(fs) > 0 {
		return fs
	}
	return l.classFiles(classname)
}

// pathFiles returns the files that path p of a report can mean. In contrast
// to resolve it does not prefer one of them: in a monorepo, a path is often
// relative to a package that the report does not name.
func (l *Locator) pathFiles(p, classname string) []string {
	if p == "" {
		return nil
	}
	p = cleanPath(p)
	same := l.byBase[path.Base(p)]
	if !strings.HasPrefix(p, "/") {
		files := ending(same, p)
		if own := keep(files, func(f string) bool { return ownsTest(f, classname+"::") }); len(own) > 0 {
			return own
		}
		return l.nearest(files)
	}
	if rel, ok := strings.CutPrefix(p, l.root+"/"); ok && l.root != "" {
		return keep(same, func(f string) bool { return f == rel })
	}
	if dependency.MatchString(p) {
		return nil
	}
	// Another mount of the tree or of a directory in it, such as in a
	// container. The name of the file alone says too little.
	longest := 2
	var files []string
	for _, f := range same {
		switch n := commonEnd(p, f); {
		case n > longest:
			longest, files = n, []string{f}
		case n == longest:
			files = append(files, f)
		}
	}
	return files
}

// commonEnd counts the names that two paths have in common at their end.
func commonEnd(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[len(as)-1-n] == bs[len(bs)-1-n] {
		n++
	}
	return n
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
	last := len(parts) - 1
	var files []string
	for _, f := range l.byStem[parts[last]] {
		if path.Ext(f) != ".py" && l.declares(f, class) {
			files = append(files, f)
		}
	}
	if len(files) > 0 {
		return l.nearest(files)
	}
	// pytest appends the classes in a module to its name.
	for n := len(parts); n > 0; n-- {
		module := strings.Join(parts[:n], "/")
		if !strings.Contains(strings.ToLower(module), "test") {
			break
		}
		py := keep(l.byStem[parts[n-1]], func(f string) bool { return path.Ext(f) == ".py" })
		if fs := ending(py, module+".py"); len(fs) > 0 {
			return l.nearest(fs)
		}
		if r, _ := utf8.DecodeRuneInString(parts[n-1]); !unicode.IsUpper(r) {
			break
		}
	}
	return nil
}

// declares reports whether f, which has the name of a class, is in the
// package or namespace of that class. Kotlin and .NET do not need the
// directories to follow it.
func (l *Locator) declares(f, class string) bool {
	scope := ""
	if i := strings.LastIndexByte(class, '.'); i > 0 {
		scope = class[:i]
	}
	if scope != "" && strings.HasSuffix("/"+path.Dir(f), "/"+strings.ReplaceAll(scope, ".", "/")) {
		return true
	}
	found := scopeLine.FindAllSubmatch(l.read(f), -1)
	for _, m := range found {
		if s := strings.ReplaceAll(string(m[1]), "`", ""); s == scope || s == class {
			return true
		}
	}
	return scope == "" && len(found) == 0
}

// ending returns the files whose path ends in p.
func ending(files []string, p string) []string {
	return keep(files, func(f string) bool { return strings.HasSuffix("/"+f, "/"+p) })
}

// nearest prefers the files below the directory the tests ran in.
func (l *Locator) nearest(files []string) []string {
	dir := strings.TrimSuffix(l.dir, "/") + "/"
	if near := keep(files, func(f string) bool { return strings.HasPrefix(f, dir) }); len(near) > 0 {
		return near
	}
	return files
}

func keep(files []string, ok func(string) bool) []string {
	var out []string
	for _, f := range files {
		if ok(f) {
			out = append(out, f)
		}
	}
	return out
}
