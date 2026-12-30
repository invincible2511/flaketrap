package junit

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

var (
	builtinSecrets = regexp.MustCompile("(?:" + strings.Join(defaultSecrets, ")|(?:") + ")")

	// The sanitizer turns the escape character into a space, and pytest
	// writes it as "#x1B".
	ansiRE = regexp.MustCompile(`(?:\x1b|#x1B| )?\[[0-9;]*m`)

	// frameREs match stack frames and source excerpts of all supported
	// runners. They change with every edit and with the scheduling of threads.
	//
	// A pattern is only tried on lines that contain the text before it.
	frameREs = []struct {
		has string
		re  *regexp.Regexp
	}{
		{"at ", regexp.MustCompile(`^at (?:(?:async|new) )?\S+ ?\(.*\)(?: in .*)?$`)}, // Java, JavaScript, .NET
		{"at ", regexp.MustCompile(`^at .*:\d+:\d+\)?$`)},                             // JavaScript
		{"... ", regexp.MustCompile(`^\.\.\. \d+ (?:more|common frames)`)},            // Java
		{"File ", regexp.MustCompile(`^File ".*", line \d+`)},                         // Python
		{".py:", regexp.MustCompile(`^\S+\.py:\d+: \w*$`)},                            // pytest
		{".rb:", regexp.MustCompile(`^\S+\.rb:\d+:in `)},                              // Ruby
		{"❯ ", regexp.MustCompile(`^❯ .*:\d+`)},                                       // Vitest
		{"|", regexp.MustCompile(`^\d+\s*\|`)},                                        // JavaScript source excerpt
		{"|", regexp.MustCompile(`^\|\s*\^*$`)},                                       // the marker below it
		{"goroutine ", regexp.MustCompile(`^goroutine \d+ \[`)},                       // Go
		{"goroutine", regexp.MustCompile(`^created by \S+ in goroutine`)},
		{".go:", regexp.MustCompile(`^\S+\.go:\d+(?: \+0x[0-9a-f]+)?$`)},
		{"(", goFunction},
	}

	goFunction = regexp.MustCompile(`^([\w./*()\[\]-]+\.[\w.*()\[\]-]+)\((?:0x.*|\{.*|\.\.\.)?\)$`)
	// A test that logs through a helper names the file of the helper.
	goTestLine  = regexp.MustCompile(`^(\s+)\S+\.go:\d+: |^()\S+_test\.go:\d+: `)
	goRaceSide  = regexp.MustCompile(`(?i)^(?:previous )?(?:atomic )?(?:read|write) at 0x`)
	pytestLine  = regexp.MustCompile(`^(?:E|>)(?:\s|$)`)
	failingLine = regexp.MustCompile(`^>\s*(?:\d+\s*\|)?`)
	// projectFrame takes the function out of a Java or .NET stack frame.
	projectFrame = regexp.MustCompile(`^at (?:[\w.-]+(?:@[\w.-]+)?/)?([\w.$<>` + "`" + `]+)\(`)
	libraries    = regexp.MustCompile(`^(?:java|javax|jdk|sun|kotlin|kotlinx|scala|junit|org\.(?:junit|opentest4j|assertj|hamcrest|mockito|testng|gradle|apache\.maven)|System|Microsoft|Xunit|NUnit|FluentAssertions|Shouldly)\.`)

	uuidRE = regexp.MustCompile(`[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}`)
	// pathRE takes the directories of files, which differ between machines,
	// but leaves the path of a URL alone.
	pathRE = regexp.MustCompile(`(?:\b[A-Za-z]:|/(?:home|Users|tmp|private|var|root|opt|usr|mnt|workspace|builds|github|codebuild|__w)\b)(?:/[\w.@~+-]+)*/`)
	// codeRE matches numbers that say which error it is.
	codeRE = regexp.MustCompile(`(?i)\b(?:ORA|PLS|TNS|SQLSTATE|SQLCODE|HTTP(?:/\d(?:\.\d)?)?|status(?: code)?|errno|TS|CS)[ :=\[(-]{0,3}\d{2,5}\b`)
	wordRE = regexp.MustCompile(`[A-Za-z0-9]{7,}`)
	dateRE = regexp.MustCompile(`\b(?:(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)[a-z]*,? )?(?:(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]* \d{1,2}|\d{1,2} (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]*)\b`)
	// numberRE takes a unit along, so that 950ms and 1.2s are the same.
	numberRE = regexp.MustCompile(`0x[0-9a-fA-F]+|(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h))+\b|\d+(?:[.,:]\d+)*`)
	// go-cmp mixes in other kinds of spaces at random.
	spaceRE = regexp.MustCompile(`[\s\p{Z}]+`)
)

// Fingerprint identifies the error behind a failure message. Two messages
// have the same fingerprint when they differ only in what changes from run
// to run: numbers, times, ids, directories and stack traces.
//
// Quarantine mutes an error with a known fingerprint. When in doubt, two
// errors must therefore get different ones: that costs a red build, while the
// opposite hides a bug.
//
// Fingerprints of different machines and versions are compared, so they must
// not depend on configured redaction, and a change here makes the errors known
// so far unknown.
func Fingerprint(raw string) string {
	sum := sha256.Sum256([]byte(signature(raw)))
	return hex.EncodeToString(sum[:8])
}

// Fingerprints splits the FailureFP of a result into one fingerprint for each
// error.
func Fingerprints(fp string) []string {
	if fp == "" {
		return nil
	}
	return strings.Split(fp, ",")
}

// maxFingerprints bounds the errors kept for one result.
const maxFingerprints = 64

// joinFingerprints combines the errors of several attempts, in an order that
// does not depend on the attempts.
func joinFingerprints(fps []string) string {
	fps = slices.Compact(slices.Sorted(slices.Values(fps)))
	return strings.Join(fps[:min(len(fps), maxFingerprints)], ",")
}

func signature(raw string) string {
	if mayHaveSecret(raw) {
		raw = builtinSecrets.ReplaceAllString(raw, redacted)
	}
	lines := strings.Split(stripANSI(raw), "\n")
	message := essential(lines)
	out := join(message, isFrame)
	if len(out) == 0 {
		out = join(message, nil)
	}
	return strings.Join(append(out, origin(lines)...), "\n")
}

// stripANSI removes colours. Without the escape character in front, "[1m30s]"
// looks like one.
func stripANSI(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range ansiRE.FindAllStringIndex(s, -1) {
		bare := s[m[0]] == '[' || s[m[0]] == ' '
		if bare && m[1] < len(s) && s[m[1]] >= '0' && s[m[1]] <= '9' {
			continue
		}
		b.WriteString(s[last:m[0]])
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// join normalizes lines, leaving out those that skip matches. Runners repeat
// the message, once as an attribute and once as text, so each line counts once.
func join(lines []string, skip func(string) bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if skip != nil && skip(line) {
			continue
		}
		line = normalize(line)
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out
}

// essential returns the lines written by the failing assertion when the
// runner marks them. Around them pytest prints the source of the test and Go
// everything that the program logged.
func essential(lines []string) []string {
	var out []string
	marked := false
	for _, l := range lines {
		if l != "" && (l[0] == 'E' || l[0] == '>') && pytestLine.MatchString(l) {
			marked = marked || l[0] == 'E'
			out = append(out, l[1:])
		}
	}
	if marked {
		return out
	}
	out = nil
	indent := -1
	for i, l := range lines {
		if m := findIn(goTestLine, ".go:", l); m != nil {
			indent = len(m[1])
			out = append(out, l[len(m[0]):])
			continue
		}
		trimmed := strings.TrimLeft(l, " \t")
		switch {
		case strings.HasPrefix(trimmed, "panic: "), strings.HasPrefix(trimmed, "fatal error: "), strings.HasPrefix(trimmed, "WARNING: DATA RACE"):
			indent = -1
			// A panic is printed again when it is recovered.
			l, _, _ = strings.Cut(l, " [recovered")
			out = append(out, l)
		case indent >= 0 && trimmed != "" && len(l)-len(trimmed) > indent:
			out = append(out, l) // the rest of a message with several lines
		case strings.TrimSpace(l) == "Call log:":
			// How often Playwright polled depends on the timing. What it
			// waited for does not.
			for _, c := range lines[i+1:] {
				if c = strings.TrimSpace(c); strings.HasPrefix(c, "- waiting for") {
					return append(slices.Clone(lines[:i]), c)
				}
			}
			return lines[:i]
		default:
			indent = -1
		}
	}
	if len(out) > 0 {
		return out
	}
	return lines
}

// origin returns what tells apart failures with the same message: the source
// line of the assertion if the report shows it, or the function that failed.
// Line numbers do not take part, since every edit changes them.
func origin(lines []string) []string {
	var races []string
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if m := findIn(failingLine, ">", l); m != nil && strings.HasSuffix(m[0], "|") {
			return []string{"in " + normalize(l[len(m[0]):])}
		}
		if strings.Contains(l, " 0x") && goRaceSide.MatchString(l) && i+1 < len(lines) {
			races = append(races, "in "+normalize(strings.TrimSpace(lines[i+1])))
		}
	}
	if len(races) > 0 {
		// Either side of a race can come first.
		return slices.Compact(slices.Sorted(slices.Values(races)))
	}
	running := false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "goroutine ") && strings.Contains(l, "[running") {
			running = true
			continue
		}
		if running {
			if m := findIn(goFunction, "(", l); m != nil && !strings.HasPrefix(m[1], "testing.") && !strings.HasPrefix(m[1], "runtime.") && !strings.HasPrefix(m[1], "runtime/") {
				return []string{"in " + normalize(m[1])}
			}
		}
		if m := findIn(projectFrame, "at ", l); m != nil && strings.Contains(m[1], ".") && !libraries.MatchString(m[1]) &&
			!strings.HasPrefix(m[1], "Object.") && !strings.HasPrefix(m[1], "Promise.") {
			return []string{"in " + normalize(m[1])}
		}
	}
	return nil
}

func isFrame(line string) bool {
	for _, f := range frameREs {
		if strings.Contains(line, f.has) && f.re.MatchString(line) {
			return true
		}
	}
	return false
}

// findIn is re.FindStringSubmatch(line) for lines that contain has, which
// every match of re does. Looking for that first is much faster.
func findIn(re *regexp.Regexp, has, line string) []string {
	if !strings.Contains(line, has) {
		return nil
	}
	return re.FindStringSubmatch(line)
}

func normalize(line string) string {
	line = strings.ReplaceAll(line, `\`, "/")
	line = uuidRE.ReplaceAllString(line, "#")
	line = pathRE.ReplaceAllString(line, "")
	line = codeRE.ReplaceAllStringFunc(line, func(code string) string {
		return strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return '\ue000' + r - '0' // out of reach of numberRE
			}
			return r
		}, code)
	})
	line = dateRE.ReplaceAllString(line, "#")
	line = wordRE.ReplaceAllStringFunc(line, func(w string) string {
		if looksRandom(w) {
			return "#"
		}
		return w
	})
	line = numberRE.ReplaceAllString(line, "#")
	return strings.TrimSpace(spaceRE.ReplaceAllString(line, " "))
}

// looksRandom reports whether w is a commit, a hash or another generated id
// rather than a name with a number in it, such as base64Encode.
func looksRandom(w string) bool {
	hexOnly, changes, digits := true, 0, 0
	for i := range len(w) {
		digit := w[i] >= '0' && w[i] <= '9'
		if digit {
			digits++
		} else if c := w[i] | 0x20; c < 'a' || c > 'f' {
			hexOnly = false
		}
		if i > 0 && digit != (w[i-1] >= '0' && w[i-1] <= '9') {
			changes++
		}
	}
	return digits > 0 && digits < len(w) && (hexOnly || changes >= 3)
}
