package quarantine

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

// SelectFormats lists the runners Select knows.
var SelectFormats = []string{"go", "pytest", "jest", "vitest", "playwright", "surefire", "gradle", "dotnet", "rspec", "cypress"}

// Select returns the arguments that make a runner run the given tests, and
// the tests that cannot be selected. The arguments may select more than was
// asked for, such as a whole class, but never less. After a Go test that
// crashed they select its whole package, because other tests did not run.
func Select(format string, tests []junit.Result) (args []string, left []junit.Result, err error) {
	if !slices.Contains(SelectFormats, format) {
		return nil, nil, fmt.Errorf("quarantine: unknown rerun format %q (want one of %s)", format, strings.Join(SelectFormats, ", "))
	}
	var entries []store.QuarantineEntry
	for _, t := range tests {
		if !selectable(format, t) {
			left = append(left, t)
			continue
		}
		entries = append(entries, store.QuarantineEntry{Classname: t.Classname, Name: t.Name, File: t.File})
	}
	if len(entries) == 0 {
		return nil, left, nil
	}
	switch format {
	case "go":
		// A cached result is not a rerun.
		args = []string{"-count=1"}
		if !slices.ContainsFunc(tests, func(t junit.Result) bool { return t.Crashed }) {
			args = append(args, "-run", goTops(entries))
		}
		args = append(args, unique(entries, func(e store.QuarantineEntry) string { return e.Classname })...)
	case "pytest":
		args = pytestIDs(entries)
	case "jest":
		// Without the files of the tests: jest-junit leaves out a file that
		// does not load, so Jest has to stumble over it again.
		args = []string{"--testNamePattern=^" + jsNames(entries, false) + "$"}
	case "vitest":
		args = append([]string{"--testNamePattern=^" + jsNames(entries, true) + "$"}, vitestFiles(entries)...)
	case "playwright":
		args = []string{"--grep=" + playwrightPattern(entries)}
	case "surefire":
		args = []string{"-Dtest=" + strings.Join(javaSelectors(entries, "#"), ",")}
	case "gradle":
		args = []string{"--rerun"} // not from the build cache
		for _, s := range javaSelectors(entries, ".") {
			args = append(args, "--tests", s)
		}
	case "dotnet":
		args = []string{"--filter", strings.Join(dotnetSelectors(entries), "|")}
	case "rspec":
		for _, n := range unique(entries, func(e store.QuarantineEntry) string { return e.Name }) {
			args = append(args, "--example", n)
		}
		args = append(args, allFiles(entries)...)
	case "cypress":
		args = []string{"--spec", strings.Join(allFiles(entries), ",")}
	}
	return args, left, nil
}

var goTest = regexp.MustCompile(`^(Test|Example|Fuzz)`)

func selectable(format string, t junit.Result) bool {
	if t.Name == junit.SuiteErrorName {
		return false
	}
	switch format {
	case "go":
		// gotestsum reports a package that does not build as TestMain.
		return t.Classname != "" && goTest.MatchString(t.Name) && t.Name != "TestMain"
	case "surefire", "gradle":
		return javaClass.MatchString(t.Classname)
	case "cypress":
		return t.File != ""
	case "pytest":
		return t.File != "" || pytestClass(strings.Split(t.Classname, "."), "") > 0 && t.Classname != ""
	}
	return true
}

var javaClass = regexp.MustCompile(`^[\pL_][\pL\pN_$]*(\.[\pL_][\pL\pN_$]*)*$`)

func unique(entries []store.QuarantineEntry, f func(store.QuarantineEntry) string) []string {
	set := map[string]bool{}
	for _, e := range entries {
		set[f(e)] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// allFiles returns the files of the entries, or nothing when one has none.
func allFiles(entries []store.QuarantineEntry) []string {
	files := unique(entries, func(e store.QuarantineEntry) string { return e.File })
	if files[0] == "" {
		return nil
	}
	return files
}

// goTops matches whole top-level tests: a pattern with subtests would also
// have to fit every other test in it.
func goTops(entries []store.QuarantineEntry) string {
	var tops []string
	for _, n := range unique(entries, func(e store.QuarantineEntry) string { top, _, _ := strings.Cut(e.Name, "/"); return top }) {
		tops = append(tops, "^"+regexp.QuoteMeta(n)+"$")
	}
	return goAlt(tops)
}

var jsFile = regexp.MustCompile(`^\.[cm]?[jt]sx?$`)

// vitestFiles limits the run to the files of the tests. Vitest writes them as
// the classname unless it is configured to write something else.
func vitestFiles(entries []store.QuarantineEntry) []string {
	files := unique(entries, func(e store.QuarantineEntry) string { return e.Classname })
	if slices.ContainsFunc(files, func(f string) bool { return !jsFile.MatchString(path.Ext(f)) }) {
		return nil
	}
	return files
}

// javaSelectors names the methods, and the whole class for a test that is
// reported by its display name.
func javaSelectors(entries []store.QuarantineEntry, sep string) []string {
	whole := map[string]bool{}
	for _, e := range entries {
		if !isJavaIdent(javaMethod(e.Name)) {
			whole[e.Classname] = true
		}
	}
	return unique(entries, func(e store.QuarantineEntry) string {
		if whole[e.Classname] {
			return e.Classname
		}
		return e.Classname + sep + javaMethod(e.Name)
	})
}

// dotnetSelectors does the same for .NET.
func dotnetSelectors(entries []store.QuarantineEntry) []string {
	return unique(entries, func(e store.QuarantineEntry) string {
		name := dotnetMethod(e.Name)
		if e.Classname != "" && strings.ContainsAny(name, " (") {
			return "FullyQualifiedName~" + dotnetEscape(e.Classname+".")
		}
		return "FullyQualifiedName=" + dotnetEscape(dotnetFQN(e.Classname, name))
	})
}
