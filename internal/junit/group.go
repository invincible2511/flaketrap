package junit

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

var (
	// sharedRE matches errors of the environment, which are the same problem
	// wherever they occur.
	sharedRE = regexp.MustCompile(`(?i)time(?:d|s)?[ -]?out|deadline exceeded|` +
		`connection (?:was |has been )?(?:refused|reset|closed|aborted|lost)|closed (?:network )?connection|` +
		`\b(?:ECONN[A-Z]+|EPIPE|EAI_AGAIN|ENOTFOUND|EADDRINUSE|EMFILE|ENOSPC|ENOMEM|EHOSTUNREACH)\b|` +
		`address already in use|no such host|name resolution|could not resolve host|unknown ?host|(?:network|host) is unreachable|` +
		`broken pipe|socket hang up|unexpected EOF|TLS handshake|` +
		`(?:failed|unable|could not|cannot|can't) (?:to )?connect|` +
		`out of memory|OutOfMemory|heap space|no space left|too many (?:open files|connections|clients|requests)|` +
		`deadlock|database (?:file )?is locked|lock wait|could not (?:obtain|acquire) lock|` +
		`(?:service|temporarily|resource) unavailable|\b(?:HTTP(?:/\d(?:\.\d)?)?|status(?: code)?)[ :=]{1,3}(?:429|50[234])\b|` +
		`expected to find element|(?:page|browser|context|target)(?:, \w+)* (?:or \w+ )?(?:has been |was )?(?:closed|crashed)`)

	// comparisonRE matches assertions about a value. "want 3, got 4" says
	// nothing about the reason, so it can be many different problems.
	comparisonRE = regexp.MustCompile(`(?i)\bassert|\bexpect|\bshould\b|\bwant(?:ed)?\b|\bgot\b|\bactual\b|not equal|mismatch|\bdiff\b`)

	// ownLineRE matches lines about the test instead of the error: testify
	// names both the test and the place.
	ownLineRE = regexp.MustCompile(`^(?:Error Trace|Test):(?:\s|$)`)

	// cypressRE matches what Cypress puts before every failed assertion.
	cypressRE = regexp.MustCompile(`Timed out retrying after \d+ms: `)

	// runtimeRE matches errors that every kind of bug can cause.
	runtimeRE = regexp.MustCompile(`(?i)\b(?:Type|Attribute|Name|Key|Index|Reference|Range|Value|UnboundLocal|NoMethod|Argument)Error\b|` +
		`null ?pointer|null ?reference|nil pointer|index ?out ?of|out of (?:range|bounds)|\bNoneType\b|\bundefined\b|\b(?:is|of|for) (?:null|nil)\b|class ?cast`)

	// These find the file in a stack frame, and the function if it is known.
	jsFrame     = regexp.MustCompile(`^at (?:async )?(?:([^()]+) \()?((?:[A-Za-z]:)?[^():]*(?::///?[^():]*)?\.[cm]?[jt]sx?):\d+:\d+\)?$`)
	vitestFrame = regexp.MustCompile(`^❯ (?:(\S+) )?(\S+\.[cm]?[jt]sx?):\d+:\d+$`)
	rubyFrame   = regexp.MustCompile(`^(?:# )?()(\S+\.rb):\d+:in `)
	// The last frame of Python is where the error was raised.
	pytestFrame = regexp.MustCompile(`^()(\S+\.py):\d+: \w*$`)
	pythonFrame = regexp.MustCompile(`^File "([^"]+\.py)", line \d+, in (\S+)$`)

	thirdParty = regexp.MustCompile(`(?:^|/)(?:node_modules|site-packages|dist-packages|gems)/|^node:|^internal/`)

	plainWordRE = regexp.MustCompile(`\pL{3,}`)
)

// minWords is how many words an error needs to say what went wrong.
const minWords = 3

// ErrorID identifies the problem behind the failure message of the test with
// this name. Different tests get the same one when it is likely that one fix
// helps them all. It is "" for a message that does not tell.
//
// Unlike a Fingerprint it mutes nothing, and it goes by the stored message, so
// that it can be worked out again later.
func ErrorID(message, name string) string {
	lines := strings.Split(stripANSI(message), "\n")
	kept := errorLines(lines, name)
	key := join(kept, nil)
	if len(key) == 0 {
		return ""
	}
	text := cypressRE.ReplaceAllString(strings.Join(kept, "\n"), "")
	if !sharedRE.MatchString(text) {
		place := origin(lines)
		if len(place) == 0 {
			place = sourceFile(lines)
		}
		if len(place) == 0 && (comparisonRE.MatchString(text) || runtimeRE.MatchString(text) || len(plainWordRE.FindAllString(strings.Join(key, " "), minWords)) < minWords) {
			return ""
		}
		key = append(key, place...)
	}
	sum := sha256.Sum256([]byte(strings.Join(key, "\n")))
	return hex.EncodeToString(sum[:8])
}

// sourceFile returns the file and function that raised an error, for reports
// where origin finds nothing. A Fingerprint does without it, because errors
// that are known already would become new.
func sourceFile(lines []string) []string {
	var python []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		for _, f := range []struct {
			has string
			re  *regexp.Regexp
		}{{"at ", jsFrame}, {"❯ ", vitestFrame}, {".rb:", rubyFrame}} {
			if m := findIn(f.re, f.has, l); m != nil && !thirdParty.MatchString(m[2]) {
				return place(m[2], m[1])
			}
		}
		if m := findIn(pytestFrame, ".py:", l); m != nil && !thirdParty.MatchString(m[2]) {
			python = place(m[2], m[1])
		} else if m := findIn(pythonFrame, "File ", l); m != nil && !thirdParty.MatchString(m[1]) {
			python = place(m[1], m[2])
		}
	}
	return python
}

// place names a file by the end of its path, because the start can differ
// between machines.
func place(file, function string) []string {
	parts := strings.Split(strings.ReplaceAll(file, `\`, "/"), "/")
	return []string{"in " + strings.Join(parts[max(0, len(parts)-3):], "/") + " " + function}
}

// maxTitle bounds an ErrorTitle, in characters.
const maxTitle = 200

// ErrorTitle returns the line of a failure message that says what went wrong,
// without the source and the log lines that some runners put before it.
func ErrorTitle(message, name string) string {
	title := ""
	for _, l := range errorLines(strings.Split(stripANSI(message), "\n"), name) {
		title = strings.TrimSpace(title + " " + spaceRE.ReplaceAllString(l, " "))
		if !strings.HasSuffix(title, ":") {
			break // else the next line has the error
		}
	}
	if r := []rune(title); len(r) > maxTitle {
		title = string(r[:maxTitle-3]) + "..."
	}
	return title
}

// errorLines returns the lines about the error itself: not the stack, the
// source, or what names the test.
func errorLines(lines []string, name string) []string {
	if e := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !pytestLine.MatchString(l) || l[0] != 'E' }); len(e) > 0 {
		lines = e // pytest marks source lines too
	}
	name = strings.TrimSpace(name)
	var out []string
	for _, l := range essential(lines) {
		l = strings.TrimSpace(l)
		if l == "" || isFrame(l) || ownLineRE.MatchString(l) || len(name) >= 4 && strings.Contains(l, name) {
			continue
		}
		out = append(out, l)
	}
	return out
}
