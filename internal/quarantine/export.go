package quarantine

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/invincible2511/flaketrap/internal/store"
)

// Formats lists the skip export formats.
var Formats = []string{"go-skip", "pytest", "jest", "vitest", "playwright", "surefire", "gradle", "dotnet", "rspec"}

// Export renders entries as skip arguments for one runner. Callers choose
// which entries to pass; BROKEN tests are dropped here as everywhere.
func Export(w io.Writer, format string, entries []store.QuarantineEntry) error {
	var live []store.QuarantineEntry
	for _, e := range entries {
		if e.Muted() {
			live = append(live, e)
		}
	}
	var lines []string
	switch format {
	case "go-skip":
		lines = goSkip(live)
	case "pytest":
		lines = pytest(live)
	case "jest":
		lines = jsNamePattern(live, false)
	case "vitest":
		lines = jsNamePattern(live, true)
	case "playwright":
		lines = playwright(live)
	case "surefire":
		lines = surefire(live)
	case "gradle":
		lines = gradle(live)
	case "dotnet":
		lines = dotnet(live)
	case "rspec":
		lines = rspec(live)
	default:
		return fmt.Errorf("quarantine: unknown export format %q (want one of %s)", format, strings.Join(Formats, ", "))
	}
	for _, l := range lines {
		if _, err := fmt.Fprintln(w, l); err != nil {
			return fmt.Errorf("quarantine: write export: %w", err)
		}
	}
	return nil
}

// ShellQuote wraps s in single quotes for POSIX shells.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellArg quotes s unless it is made only of characters that are safe
// unquoted, which keeps ordinary package paths readable.
func shellArg(s string) string {
	safe := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/~-", r))
	})
	if safe {
		return s
	}
	return ShellQuote(s)
}

func alternation(parts []string) string {
	sort.Strings(parts)
	parts = dedupe(parts)
	if len(parts) == 1 {
		return parts[0]
	}
	return "(?:" + strings.Join(parts, "|") + ")"
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// goSkip writes one go test call per package. go test -skip splits its
// pattern on "/" into one regexp per subtest level, so tests at different
// depths cannot share one pattern; those that do not fit are listed as
// comments for mute mode instead.
func goSkip(entries []store.QuarantineEntry) []string {
	byPkg := map[string][][]string{}
	for _, e := range entries {
		byPkg[e.Classname] = append(byPkg[e.Classname], strings.Split(e.Name, "/"))
	}
	pkgs := make([]string, 0, len(byPkg))
	for p := range byPkg {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	var out []string
	for _, pkg := range pkgs {
		paths := byPkg[pkg]
		sort.Slice(paths, func(i, j int) bool { return strings.Join(paths[i], "/") < strings.Join(paths[j], "/") })
		fit, rest := goPattern(paths)
		target := "./..."
		if pkg != "" {
			target = pkg
		}
		out = append(out, "go test -skip "+ShellQuote(fit)+" "+shellArg(target))
		for _, p := range rest {
			out = append(out, "# cannot also skip "+pkg+" "+strings.Join(p, "/")+"; keep it in mute mode")
		}
	}
	return out
}

// goPattern builds a -skip pattern. Top-level tests share one alternation;
// otherwise subtests of one parent at the same depth share one pattern.
func goPattern(paths [][]string) (string, [][]string) {
	quote := func(s string) string { return "^" + regexp.QuoteMeta(s) + "$" }
	var top []string
	var deep [][]string
	for _, p := range paths {
		if len(p) == 1 {
			top = append(top, quote(p[0]))
		} else {
			deep = append(deep, p)
		}
	}
	if len(top) > 0 {
		var rest [][]string
		for _, p := range deep {
			// Skipping a parent skips its subtests.
			if !slices.Contains(top, quote(p[0])) {
				rest = append(rest, p)
			}
		}
		return goAlt(top), rest
	}
	first := deep[0]
	var leaves []string
	var rest [][]string
	for _, p := range deep {
		if len(p) == len(first) && strings.Join(p[:len(p)-1], "/") == strings.Join(first[:len(first)-1], "/") {
			leaves = append(leaves, quote(p[len(p)-1]))
		} else {
			rest = append(rest, p)
		}
	}
	elems := make([]string, 0, len(first))
	for _, e := range first[:len(first)-1] {
		elems = append(elems, quote(e))
	}
	return strings.Join(append(elems, goAlt(leaves)), "/"), rest
}

func goAlt(anchored []string) string {
	if len(anchored) == 1 {
		return anchored[0]
	}
	inner := make([]string, len(anchored))
	for i, a := range anchored {
		inner[i] = strings.TrimSuffix(strings.TrimPrefix(a, "^"), "$")
	}
	return "^(" + strings.Join(inner, "|") + ")$"
}

// pytest writes one --deselect node id per line. Without a file attribute
// (xunit2) the module path is rebuilt from the dotted classname.
func pytest(entries []store.QuarantineEntry) []string {
	ids := pytestIDs(entries)
	for i, id := range ids {
		ids[i] = "--deselect " + ShellQuote(id)
	}
	return ids
}

func pytestIDs(entries []store.QuarantineEntry) []string {
	var out []string
	for _, e := range entries {
		segs := strings.Split(e.Classname, ".")
		classStart := pytestClass(segs, e.File)
		if e.File == "" && (classStart == 0 || e.Classname == "") {
			continue // nothing names the module
		}
		file := e.File
		if file == "" {
			file = strings.Join(segs[:classStart], "/") + ".py"
		}
		id := file
		for _, c := range segs[classStart:] {
			id += "::" + c
		}
		out = append(out, id+"::"+e.Name)
	}
	sort.Strings(out)
	return out
}

// pytestClass returns where the classes start in a dotted classname: after the
// module if the file is known, and else at the capitalized names at the end.
func pytestClass(segs []string, file string) int {
	if module := strings.TrimSuffix(path.Base(file), ".py"); file != "" {
		for i, s := range slices.Backward(segs) {
			if s == module {
				return i + 1
			}
		}
	}
	start := len(segs)
	for start > 0 {
		if r, _ := utf8.DecodeRuneInString(segs[start-1]); !unicode.IsUpper(r) {
			break
		}
		start--
	}
	return start
}

// jsNamePattern writes -t with a negative lookahead over full test names.
// jest-junit already writes the name Jest matches. Vitest's junit reporter
// joins describe blocks with " > ", which may differ from the separator its
// -t matching uses, so either is accepted between levels.
func jsNamePattern(entries []store.QuarantineEntry, vitest bool) []string {
	if len(entries) == 0 {
		return nil
	}
	return []string{"-t " + ShellQuote("^(?!"+jsNames(entries, vitest)+"$)")}
}

func jsNames(entries []store.QuarantineEntry, vitest bool) string {
	var names []string
	for _, e := range entries {
		if !vitest {
			names = append(names, regexp.QuoteMeta(e.Name))
			continue
		}
		levels := strings.Split(e.Name, " > ")
		for i, l := range levels {
			levels[i] = regexp.QuoteMeta(l)
		}
		names = append(names, strings.Join(levels, "(?: > | )"))
	}
	return alternation(names)
}

// playwright writes --grep-invert. Playwright greps the title path joined
// by spaces (project, spec file, describe blocks, title) followed by any
// tags. Anchoring on the spec file keeps "login works" from also matching
// "admin login works".
func playwright(entries []store.QuarantineEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	return []string{"--grep-invert " + ShellQuote(playwrightPattern(entries))}
}

func playwrightPattern(entries []store.QuarantineEntry) string {
	var names []string
	for _, e := range entries {
		title := strings.ReplaceAll(e.Name, " › ", " ")
		if e.Classname != "" {
			title = e.Classname + " " + title
		}
		names = append(names, regexp.QuoteMeta(title))
	}
	return `(?:^| )` + alternation(names) + `(?: @\S+)*$`
}

// javaMethod strips parameters and invocation indexes: "sums(int)[1]" and
// "disabled()" become "sums" and "disabled".
func javaMethod(name string) string {
	if i := strings.IndexAny(name, "(["); i >= 0 {
		return name[:i]
	}
	return name
}

// isJavaIdent reports whether s can be a method name. Gradle reports a
// JUnit 5 display name ("[1] 1, 2, 3", "handles café input") instead of
// the method, and no filter can select a test by that.
func isJavaIdent(s string) bool {
	for i, r := range s {
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || i > 0 && unicode.IsDigit(r)) {
			return false
		}
	}
	return s != ""
}

// javaTargets splits entries into class+sep+method names and comments for
// the ones reported only by display name.
func javaTargets(entries []store.QuarantineEntry, sep, comment string) (names, skipped []string) {
	for _, e := range entries {
		m := javaMethod(e.Name)
		if !isJavaIdent(m) {
			skipped = append(skipped, comment+" cannot skip "+e.Classname+" "+e.Name+": reported by display name; keep it in mute mode")
			continue
		}
		names = append(names, e.Classname+sep+m)
	}
	sort.Strings(names)
	sort.Strings(skipped)
	return dedupe(names), skipped
}

// surefire writes an excludes file for -Dsurefire.excludesFile.
func surefire(entries []store.QuarantineEntry) []string {
	names, skipped := javaTargets(entries, "#", "#")
	out := append([]string{"# mvn test -Dsurefire.excludesFile=.flaketrap/surefire-excludes.txt (Surefire 3.0.0-M6 or later)"}, skipped...)
	return append(out, names...)
}

func gradle(entries []store.QuarantineEntry) []string {
	names, skipped := javaTargets(entries, ".", "//")
	out := append([]string{}, skipped...)
	out = append(out, "tasks.test {", "    filter {")
	for _, n := range names {
		// Kotlin and Groovy both interpolate "$", which nested Java
		// classes contain.
		esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(n)
		out = append(out, `        excludeTestsMatching("`+esc+`")`)
	}
	return append(out, "    }", "}")
}

// dotnet writes a --filter on FullyQualifiedName. The name is already fully
// qualified with the default logger format; with MethodFormat=Class it
// starts with the class, and trx2junit gives the bare method.
func dotnet(entries []store.QuarantineEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	var conds []string
	for _, e := range entries {
		conds = append(conds, "FullyQualifiedName!="+dotnetEscape(dotnetFQN(e.Classname, dotnetMethod(e.Name))))
	}
	sort.Strings(conds)
	return []string{"--filter " + ShellQuote(strings.Join(dedupe(conds), "&"))}
}

// dotnetMethod drops a theory's argument list, but keeps parentheses that are
// part of a display name in the middle.
func dotnetMethod(name string) string {
	if i := strings.IndexByte(name, '('); i >= 0 && strings.HasSuffix(name, ")") {
		return name[:i]
	}
	return name
}

// dotnetFQN joins class and method. A MethodFormat=Class name starts with
// the trailing part of the class ("CalculatorTests+WhenEmpty.IsEmpty"),
// which must not be repeated.
func dotnetFQN(class, name string) string {
	if class == "" || strings.HasPrefix(name, class+".") {
		return name
	}
	for i := 1; i < len(class); i++ {
		if c := class[i-1]; c == '.' || c == '+' {
			if tail := class[i:]; strings.HasPrefix(name, tail+".") {
				return class + name[len(tail):]
			}
		}
	}
	return class + "." + name
}

// dotnetEscape escapes the characters dotnet test --filter treats as
// syntax.
func dotnetEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\()&|=!~,`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func rspec(entries []store.QuarantineEntry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, rubyString(e.Name))
	}
	sort.Strings(names)
	out := []string{"QUARANTINED = ["}
	for _, n := range dedupe(names) {
		out = append(out, "  "+n+",")
	}
	return append(out, "].freeze", "",
		"RSpec.configure do |config|",
		"  config.filter_run_excluding full_description: ->(d) { QUARANTINED.include?(d) }",
		"end")
}

func rubyString(s string) string {
	// Escaping every "#" covers #{...}, #$global and #@ivar interpolation.
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "#", `\#`)
	return `"` + r.Replace(s) + `"`
}
