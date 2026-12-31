// Package junit parses JUnit XML from many test runners into one normalised
// result per test, with retries folded into attempt counts.
package junit

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/invincible2511/flaketrap/internal/identity"
)

// Outcome is the final result of a test in one run.
type Outcome string

const (
	Passed  Outcome = "passed"
	Failed  Outcome = "failed"
	Skipped Outcome = "skipped"
)

// Result is one test in one report. Retries are attempts on one result:
// Attempts counts executions and FailedAttempts the failing ones, so a
// pass after a retry is Passed with FailedAttempts > 0.
type Result struct {
	Key       string `json:"key"`
	Classname string `json:"classname"`
	Name      string `json:"name"`
	File      string `json:"file,omitempty"`
	// IdentityFile is File when the file is part of the test's identity.
	IdentityFile   string  `json:"identity_file,omitempty"`
	Variant        string  `json:"variant,omitempty"`
	Outcome        Outcome `json:"outcome"`
	Attempts       int     `json:"attempts"`
	FailedAttempts int     `json:"failed_attempts"`
	DurationMS     int64   `json:"duration_ms"`
	Message        string  `json:"message,omitempty"`
	// FailureFP holds the fingerprints of the errors of all failed attempts,
	// see Fingerprints.
	FailureFP string `json:"failure_fp,omitempty"`
	// Runner is the test runner that wrote the report, if it is clear.
	Runner string `json:"runner,omitempty"`
	// NotRun marks a skipped test that should have run: Playwright gives up
	// on tests that depend on a failed one.
	NotRun bool `json:"-"`
	// Crashed marks a failed Go test that ended the test process, so the
	// tests after it did not run and may be missing.
	Crashed bool `json:"-"`
}

// Limits bound the work done on one report.
type Limits struct {
	MaxBytes int64 // decompressed size
	MaxCases int
	MaxDepth int
}

// DefaultLimits match the documented upload limits.
var DefaultLimits = Limits{MaxBytes: 500 << 20, MaxCases: 200_000, MaxDepth: 64}

func (l Limits) withDefaults() Limits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultLimits.MaxBytes
	}
	if l.MaxCases <= 0 {
		l.MaxCases = DefaultLimits.MaxCases
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = DefaultLimits.MaxDepth
	}
	return l
}

// Options configure Parse. Zero values use DefaultLimits, whitespace-only
// normalisation and no redaction beyond truncation.
type Options struct {
	Limits     Limits
	Normalizer *identity.Normalizer
	Redactor   *Redactor
}

var (
	ErrTooLarge   = errors.New("junit: report exceeds size limit")
	ErrTooMany    = errors.New("junit: report exceeds test case limit")
	ErrTooDeep    = errors.New("junit: report exceeds nesting limit")
	ErrNotJUnit   = errors.New("junit: root element is not testsuites or testsuite")
	ErrEmptyInput = errors.New("junit: empty report")
)

// SuiteErrorName names the result standing in for a suite that reported
// errors without any test case.
const SuiteErrorName = "[suite error]"

// maxRawMessage bounds failure text held in memory before redaction.
const maxRawMessage = 64 << 10

// boundedText keeps the start and the end of a text. The end matters because
// Go reports put the error after everything that the test logged.
type boundedText struct{ head, tail []byte }

func (b *boundedText) write(s string) {
	n := min(len(s), maxRawMessage/2-len(b.head))
	b.head, s = append(b.head, s[:n]...), s[n:]
	b.tail = append(b.tail, s[max(0, len(s)-maxRawMessage/2):]...)
	if len(b.tail) > maxRawMessage {
		b.tail = append(b.tail[:0], b.tail[len(b.tail)-maxRawMessage/2:]...)
	}
}

func (b *boundedText) string() string {
	return strings.TrimSpace(string(b.head) + string(b.tail[max(0, len(b.tail)-maxRawMessage/2):]))
}

type rawCase struct {
	suite, hostname       string
	classname, name, file string
	seconds               float64
	outcome               Outcome
	failures              int
	flaky, reruns         int
	// skipReason is set when the report says that the test itself, not a
	// failure elsewhere, caused the skip.
	skipReason, crashed bool
	// msg is the text of the first failure that has one.
	msg string
	fps []string
	// text collects the failure that is being read.
	text boundedText
}

func (c *rawCase) endFailure() {
	raw := c.text.string()
	c.text = boundedText{}
	c.crashed = goCrashed(raw)
	if c.msg == "" {
		c.msg = raw
	}
	if fp := Fingerprint(raw); !slices.Contains(c.fps, fp) && len(c.fps) < maxFingerprints {
		c.fps = append(c.fps, fp)
	}
}

var (
	goPanic = regexp.MustCompile(`(?m)^(panic|fatal error): `)
	goRun   = regexp.MustCompile(`(?m)^=== RUN `)
)

// goCrashed reports whether the text of a failed Go test shows that the test
// process ended before the test did.
func goCrashed(raw string) bool {
	return strings.HasPrefix(raw, "No test result found") || // go-junit-report
		goRun.MatchString(raw) && !strings.Contains(raw, "--- FAIL: ") || // gotestsum, for example after os.Exit
		goPanic.MatchString(raw) && strings.Contains(raw, "\ngoroutine ")
}

// goOutput looks for a panic in an output that comes in parts.
type goOutput struct {
	panicked, goroutine bool
	// last is the byte before the next part, or 0 at the start.
	last byte
}

func (o *goOutput) write(part []byte) {
	if len(part) == 0 {
		return
	}
	o.goroutine = o.goroutine || bytes.Contains(part, []byte("\ngoroutine ")) || o.last == '\n' && bytes.HasPrefix(part, []byte("goroutine "))
	lines := part
	if o.last != 0 && o.last != '\n' {
		// The part starts in the middle of a line.
		_, lines, _ = bytes.Cut(part, []byte{'\n'})
	}
	o.panicked = o.panicked || goPanic.Match(lines)
	o.last = part[len(part)-1]
}

func (o *goOutput) crashed() bool { return o.panicked && o.goroutine }

// Parse reads one JUnit XML document, optionally gzip-compressed. It never
// keeps system-out or system-err.
func Parse(r io.Reader, opt Options) ([]Result, error) {
	lim := opt.Limits.withDefaults()
	in, err := decompress(r)
	if err != nil {
		return nil, err
	}
	cr := &capReader{r: io.LimitReader(in, lim.MaxBytes+1), max: lim.MaxBytes}
	var d detector
	cases, hostIsVariant, err := scan(newSanitizer(cr), lim, &d)
	if err != nil {
		return nil, err
	}
	return fold(cases, hostIsVariant, d.result(cases, hostIsVariant), opt), nil
}

// IsReport reports whether an XML document starts like a JUnit report. It reads
// only the beginning.
func IsReport(r io.Reader) bool {
	in, err := decompress(r)
	if err != nil {
		return false
	}
	d := xml.NewDecoder(newSanitizer(io.LimitReader(in, 1<<20)))
	d.CharsetReader = charsetReader
	for {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		if t, ok := tok.(xml.StartElement); ok {
			return t.Name.Local == "testsuites" || t.Name.Local == "testsuite"
		}
	}
}

func decompress(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(3)
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("junit: gzip: %w", err)
		}
		return zr, nil
	}
	if bytes.HasPrefix(head, []byte("\xef\xbb\xbf")) {
		_, _ = br.Discard(3)
	}
	return br, nil
}

type capReader struct {
	r    io.Reader
	read int64
	max  int64
}

func (c *capReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	if c.read > c.max {
		return n, ErrTooLarge
	}
	return n, err
}

// scan also reports whether testsuite hostnames name a variant. Playwright
// puts the project there and is the only runner whose root testsuites
// element carries an id attribute.
func scan(r io.Reader, lim Limits, runner *detector) (cases []*rawCase, hostIsVariant bool, err error) {
	d := xml.NewDecoder(r)
	d.CharsetReader = charsetReader

	type suite struct {
		name, hostname string
		// declared errors and failures, and test cases seen inside
		declared, cases int
		// first is the index of the first case of this suite.
		first int
		out   goOutput
	}
	var (
		suites []suite
		stack  []string
		cur    *rawCase
		// capture is the stack depth of the failure element whose text is
		// being collected, or 0.
		capture int
		sawRoot bool
		docFile string
	)
	for {
		tok, terr := d.Token()
		if terr == io.EOF {
			break
		}
		if terr != nil {
			if errors.Is(terr, ErrTooLarge) {
				return nil, false, ErrTooLarge
			}
			return nil, false, fmt.Errorf("junit: malformed XML: %w", terr)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) >= lim.MaxDepth {
				return nil, false, ErrTooDeep
			}
			name := t.Name.Local
			if cur == nil {
				runner.element(t, !sawRoot)
			}
			if !sawRoot {
				if name != "testsuites" && name != "testsuite" {
					return nil, false, ErrNotJUnit
				}
				sawRoot = true
				_, hasID := attrOK(t, "id")
				hostIsVariant = hasID && name == "testsuites"
			}
			stack = append(stack, name)
			switch {
			case name == "testsuite":
				errs, _ := strconv.Atoi(strings.TrimSpace(attr(t, "errors")))
				fails, _ := strconv.Atoi(strings.TrimSpace(attr(t, "failures")))
				suites = append(suites, suite{name: attr(t, "name"), hostname: attr(t, "hostname"), declared: errs + fails, first: len(cases)})
				// mocha-junit-reporter puts the spec file only on the
				// "Root Suite" element that precedes the real suites.
				if docFile == "" {
					docFile = attr(t, "file")
				}
			case name == "testcase":
				if len(cases) >= lim.MaxCases {
					return nil, false, ErrTooMany
				}
				cur = &rawCase{
					classname: attr(t, "classname"),
					name:      attr(t, "name"),
					file:      attr(t, "file"),
					outcome:   Passed,
				}
				cur.seconds, _ = strconv.ParseFloat(strings.TrimSpace(attr(t, "time")), 64)
				if n := len(suites); n > 0 {
					cur.suite, cur.hostname = suites[n-1].name, suites[n-1].hostname
				}
				for i := range suites {
					suites[i].cases++
				}
				if cur.file == "" {
					cur.file = docFile
				}
			case cur != nil:
				startInCase(cur, t, len(stack), &capture)
			}
		case xml.EndElement:
			n := len(stack)
			if n == 0 {
				continue
			}
			name := stack[n-1]
			stack = stack[:n-1]
			if capture == n {
				capture = 0
				cur.endFailure()
			}
			switch name {
			case "testsuite":
				if len(suites) > 0 {
					su := suites[len(suites)-1]
					suites = suites[:len(suites)-1]
					if su.out.crashed() {
						for _, c := range cases[su.first:] {
							c.crashed = c.crashed || c.outcome == Failed
						}
					}
					// A suite that failed before running anything, such as a
					// spec file that does not import, reports errors but has
					// no test case. Keep it as a failure so it is never
					// mistaken for a clean or fully quarantined run.
					if su.declared > 0 && su.cases == 0 {
						if len(cases) >= lim.MaxCases {
							return nil, false, ErrTooMany
						}
						c := &rawCase{suite: su.name, hostname: su.hostname, classname: su.name, name: SuiteErrorName,
							file: docFile, outcome: Failed, failures: 1}
						c.text.write(fmt.Sprintf("suite %q reported %d errors or failures but no test case", su.name, su.declared))
						c.endFailure()
						cases = append(cases, c)
					}
				}
			case "testcase":
				if cur != nil {
					cases = append(cases, cur)
					cur = nil
				}
			}
		case xml.CharData:
			if cur == nil && len(suites) > 0 && stack[len(stack)-1] == "system-out" {
				// go-junit-report puts a panic here, not into the test.
				suites[len(suites)-1].out.write(t)
			}
			if cur == nil || capture == 0 {
				continue
			}
			if !insideOutput(stack[capture:]) {
				cur.text.write(string(t))
			}
		}
	}
	if !sawRoot {
		return nil, false, ErrEmptyInput
	}
	return cases, hostIsVariant, nil
}

func startInCase(c *rawCase, t xml.StartElement, depth int, capture *int) {
	failure := true
	switch t.Name.Local {
	case "failure", "error":
		// Vitest writes one failure element per failed attempt.
		c.outcome = Failed
		c.failures++
	case "skipped":
		if c.outcome != Failed {
			c.outcome = Skipped
		}
		failure = false
	case "property":
		if n := attr(t, "name"); n == "skip" || n == "fixme" {
			c.skipReason = true
		}
		failure = false
	case "flakyFailure", "flakyError":
		c.flaky++
	case "rerunFailure", "rerunError":
		c.reruns++
	default:
		failure = false
	}
	if failure && *capture == 0 {
		*capture = depth
		if m := attr(t, "message"); m != "" {
			c.text.write(m + "\n")
		}
	}
}

// insideOutput reports whether the open elements include captured stdout
// or stderr, which is never stored.
func insideOutput(open []string) bool {
	for _, name := range open {
		if name == "system-out" || name == "system-err" {
			return true
		}
	}
	return false
}

func attr(t xml.StartElement, name string) string {
	v, _ := attrOK(t, name)
	return v
}

func attrOK(t xml.StartElement, name string) (string, bool) {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value, true
		}
	}
	return "", false
}

func charsetReader(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(label) {
	case "us-ascii", "ascii", "utf8":
		return in, nil
	case "iso-8859-1", "latin1", "latin-1":
		return latin1Reader{bufio.NewReader(in)}, nil
	}
	return nil, fmt.Errorf("unsupported charset %q", label)
}

type latin1Reader struct{ r *bufio.Reader }

func (l latin1Reader) Read(p []byte) (int, error) {
	n := 0
	for n+2 <= len(p) {
		b, err := l.r.ReadByte()
		if err != nil {
			if n > 0 {
				return n, nil
			}
			return 0, err
		}
		if b < 0x80 {
			p[n] = b
			n++
			continue
		}
		p[n], p[n+1] = 0xc0|b>>6, 0x80|b&0x3f
		n += 2
	}
	return n, nil
}

type groupKey struct{ key, variant string }

// fold normalises names and groups repeated test cases (Gradle test-retry,
// gotestsum --rerun-fails) into one result, keeping report order.
func fold(cases []*rawCase, hostIsVariant bool, runner string, opt Options) []Result {
	all := make([]Result, 0, len(cases))
	for _, c := range cases {
		classname := c.classname
		if strings.TrimSpace(classname) == "" {
			classname = c.suite
		}
		cn, n := opt.Normalizer.Names(classname, c.name)
		r := Result{
			Classname:  cn,
			Name:       n,
			File:       normFile(c.file),
			Outcome:    c.outcome,
			DurationMS: int64(c.seconds * 1000),
			Runner:     runner,
		}
		// Without a classname, tests with one title in different files
		// (Jest, Cypress) are only told apart by the file.
		if cn == "" {
			r.IdentityFile = r.File
		}
		r.Key = identity.Key(cn, n, r.IdentityFile)
		if hostIsVariant {
			r.Variant = c.hostname
			r.NotRun = c.outcome == Skipped && !c.skipReason
		}
		r.Crashed = c.outcome == Failed && c.crashed
		switch c.outcome {
		case Passed:
			r.Attempts, r.FailedAttempts = 1+c.flaky, c.flaky
		case Failed:
			r.Attempts = c.failures + c.reruns
			r.FailedAttempts = r.Attempts
		}
		if c.msg != "" {
			r.Message = opt.Redactor.Clean(c.msg)
		}
		r.FailureFP = joinFingerprints(c.fps)
		all = append(all, r)
	}
	return Combine(all)
}

// Combine folds results with the same key and variant into one, in order
// of first appearance. Use it for the reports of one run. Occurrences from
// different files are different tests, never retries, so the later one
// gets its file added to its identity instead.
func Combine(rs []Result) []Result {
	var out []Result
	index := map[groupKey]int{}
	for _, r := range rs {
		k := groupKey{r.Key, r.Variant}
		if i, seen := index[k]; seen && otherFile(out[i].File, r.File) {
			r.IdentityFile = r.File
			r.Key = identity.Key(r.Classname, r.Name, r.File)
			k = groupKey{r.Key, r.Variant}
		}
		if i, seen := index[k]; seen && !otherFile(out[i].File, r.File) {
			merge(&out[i], r)
			continue
		}
		index[k] = len(out)
		out = append(out, r)
	}
	return out
}

// Rerun adds the results of running failed tests again to those of the first
// run. A runner may have to run other tests along with them: a pass of a test
// that passed before adds nothing, but a failure counts, and so does a test
// that the first run did not get to. Both arguments are combined, see
// Combine.
func Rerun(first, again []Result) []Result {
	type name struct{ classname, name, variant string }
	index := map[name][]int{}
	out := slices.Clone(first)
	for i, r := range out {
		n := name{r.Classname, r.Name, r.Variant}
		index[n] = append(index[n], i)
	}
	for _, r := range again {
		if r.Outcome == Skipped {
			continue
		}
		// Not by key: whether the file is part of it depends on the other
		// tests in the report.
		var match []int
		for _, i := range index[name{r.Classname, r.Name, r.Variant}] {
			if !otherFile(out[i].File, r.File) {
				match = append(match, i)
			}
		}
		switch {
		case len(match) == 1:
			if prev := &out[match[0]]; prev.Outcome != Passed || r.FailedAttempts > 0 {
				merge(prev, r)
			}
		case len(match) == 0 || r.Outcome == Failed:
			out = append(out, r)
		}
	}
	return out
}

func otherFile(a, b string) bool { return a != "" && b != "" && a != b }

func normFile(f string) string {
	f = strings.ReplaceAll(strings.TrimSpace(f), `\`, "/")
	return strings.TrimPrefix(f, "./")
}

// merge folds a later occurrence of the same test into prev. The last
// executed occurrence decides the outcome; skips never override a run.
func merge(prev *Result, next Result) {
	if next.Outcome != Skipped {
		prev.Outcome, prev.NotRun, prev.Crashed = next.Outcome, false, next.Crashed
	}
	prev.Attempts += next.Attempts
	prev.FailedAttempts += next.FailedAttempts
	prev.DurationMS += next.DurationMS
	if prev.File == "" {
		prev.File = next.File
	}
	if prev.Message == "" {
		prev.Message = next.Message
	}
	prev.FailureFP = joinFingerprints(append(Fingerprints(prev.FailureFP), Fingerprints(next.FailureFP)...))
}
