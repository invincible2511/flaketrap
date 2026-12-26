package report

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	// maxPerRequest is GitHub's limit on annotations in one request; an
	// update appends its annotations to those already there.
	maxPerRequest = 50
	// maxAnnotations keeps a build that breaks every test from flooding the
	// pull request. The summary table still lists them.
	maxAnnotations = 100
	maxTitleRunes  = 255
)

type checkRequest struct {
	Name       string      `json:"name"`
	HeadSHA    string      `json:"head_sha,omitempty"`
	ExternalID string      `json:"external_id,omitempty"`
	DetailsURL string      `json:"details_url,omitempty"`
	Status     string      `json:"status"`
	Conclusion string      `json:"conclusion"`
	Output     checkOutput `json:"output"`
}

type checkOutput struct {
	Title       string       `json:"title"`
	Summary     string       `json:"summary"`
	Annotations []annotation `json:"annotations,omitempty"`
}

type annotation struct {
	Path       string `json:"path"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Level      string `json:"annotation_level"`
	Title      string `json:"title"`
	Message    string `json:"message"`
	RawDetails string `json:"raw_details,omitempty"`
}

// writeCheck writes the bodies of GitHub check run requests, one per line:
// the first creates the check run, the others update it with more
// annotations.
func writeCheck(w io.Writer, sum store.RunSummary, opt RunOptions) error {
	r := sum.Run
	sha := cmp.Or(opt.HeadSHA, r.SHA)
	if sha == "" {
		return errors.New("report: a check run needs a commit SHA")
	}
	var md strings.Builder
	if err := writeRunMarkdown(&md, sum, opt); err != nil {
		return err
	}
	_, summary, _ := strings.Cut(md.String(), "\n") // the marker line
	title, note, ok := checkVerdict(sum, opt.ExitCode)
	if note != "" {
		summary = note + "\n\n" + summary
	}
	anns, more := annotations(sum.Tests, opt.Checkout)
	if more > 0 {
		summary += fmt.Sprintf("\nThe first %d tests are annotated; %d more are not.\n", len(anns), more)
	}
	req := checkRequest{
		Name: "flaketrap: " + r.Suite, HeadSHA: sha, ExternalID: strconv.FormatInt(r.ID, 10),
		Status: "completed", Conclusion: "failure",
		Output: checkOutput{Title: title, Summary: summary},
	}
	if r.Variant != "" {
		req.Name += " (" + r.Variant + ")"
	}
	if ok {
		req.Conclusion = "success"
	}
	if base := strings.TrimRight(opt.BaseURL, "/"); base != "" {
		req.DetailsURL = fmt.Sprintf("%s/runs/%d", base, r.ID)
	}
	enc := json.NewEncoder(w)
	for first := true; first || len(anns) > 0; first = false {
		n := min(len(anns), maxPerRequest)
		req.Output.Annotations, anns = anns[:n], anns[n:]
		if err := enc.Encode(req); err != nil {
			return fmt.Errorf("report: encode check run: %w", err)
		}
		req.HeadSHA = ""
	}
	return nil
}

// checkVerdict decides the check run. With an exit status it agrees with
// the CI step that ran the tests; without one, any failure that is not
// muted fails it.
func checkVerdict(sum store.RunSummary, exit *int) (title, note string, ok bool) {
	c := countRun(sum)
	open := c.failed - c.muted
	switch {
	case open > 0:
		title = fmt.Sprintf("%d of %d failures not quarantined", open, c.failed)
	case c.muted > 0:
		title = fmt.Sprintf("Every failure is quarantined (%d)", c.muted)
	case c.retried > 0:
		title = fmt.Sprintf("No test failed, %d passed on retry", c.retried)
	default:
		title = "No test failed"
	}
	if exit == nil {
		return title, "", open == 0
	}
	if *exit != 0 && open == 0 {
		title = fmt.Sprintf("Test command exited with status %d", *exit)
		note = fmt.Sprintf("The test command exited with status %d, but no failing test explains it. Look for a build error, a crash or an unreadable report in the job log.", *exit)
	}
	return title, note, *exit == 0
}

// annotations returns one annotation for each test whose source file is
// known, most important first, and how many the limit left out.
func annotations(tests []store.RunTest, co Checkout) ([]annotation, int) {
	rank := func(t store.RunTest) int {
		switch {
		case t.Outcome != "failed":
			return 2
		case t.Muted():
			return 1
		}
		return 0
	}
	tests = slices.Clone(tests)
	slices.SortStableFunc(tests, func(a, b store.RunTest) int { return rank(a) - rank(b) })
	loc := newLocator(co)
	var out []annotation
	more := 0
	for _, t := range tests {
		file, line, ok := loc.find(t)
		if !ok {
			continue
		}
		if len(out) == maxAnnotations {
			more++
			continue
		}
		title := t.Key
		if t.Variant != "" {
			title += " (" + t.Variant + ")"
		}
		msg := fmt.Sprintf("%s. %d of %d attempts failed.", label(t), t.FailedAttempts, t.Attempts)
		if t.Outcome != "failed" {
			msg = fmt.Sprintf("%s. Passed on retry after %d of %d attempts failed.", label(t), t.FailedAttempts, t.Attempts)
		}
		if m := firstLine(t.Message, 200); m != "" {
			msg += "\n" + m
		}
		out = append(out, annotation{
			Path: file, StartLine: line, EndLine: line,
			Level: []string{"failure", "warning", "notice"}[rank(t)],
			Title: firstLine(title, maxTitleRunes), Message: msg, RawDetails: t.Message,
		})
	}
	return out, more
}

// Checkout describes the git working tree the tests ran in. Without it no
// test can be tied to a file.
type Checkout struct {
	// Root is the absolute path of the tree and Dir the directory the tests
	// ran in, relative to Root. Both use slashes.
	Root, Dir string
	// Files are the tracked files, relative to Root.
	Files []string
}

type locator struct {
	root, dir string
	byBase    map[string][]string
}

func newLocator(co Checkout) *locator {
	l := &locator{root: strings.TrimRight(cleanPath(co.Root), "/"), dir: co.Dir, byBase: map[string][]string{}}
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

// find returns the file and line of t's failure. A line in the test's own
// file wins over one in a helper or in the code under test, because that
// is where a reader looks for the test.
func (l *locator) find(t store.RunTest) (string, int, bool) {
	own, _ := l.resolve(t.File, t.Key)
	file, line, best := own, 1, -1
	for _, m := range sourceRef.FindAllStringSubmatch(t.Message, -1) {
		n, _ := strconv.Atoi(m[2])
		f, sure := l.resolve(m[1], t.Key)
		if f == "" || n == 0 || own != "" && f != own {
			continue
		}
		rank := 0
		if sure {
			rank += 2
		}
		if ownsTest(f, t.Key) {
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
func (l *locator) resolve(p, key string) (file string, sure bool) {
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
