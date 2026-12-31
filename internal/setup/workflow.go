package setup

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Options are what goes into each changed step.
type Options struct {
	// Name is the file name of the workflow without its extension. The import
	// of past runs uses the same name for the suite.
	Name string
	// Version is the release of the action, without the leading v.
	Version string
	// Server can be empty.
	Server string
	// Scripts returns the scripts of the package.json in a directory.
	Scripts func(dir string) map[string]string
}

// Step is a step of a workflow that runs tests. It has no Runner if it only
// looks like one.
type Step struct {
	Job, Suite string
	Line       int
	Plan
	// Reason says why the step was not changed, or is empty.
	Reason string
	// CanComment is whether the job may comment on pull requests.
	CanComment bool
}

const (
	action     = "invincible2511/flaketrap"
	partOfMore = "the test command is part of a longer one"
)

// oddBreak matches what also ends a line in YAML, but not in an editor.
var oddBreak = regexp.MustCompile("[\r\u0085\u2028\u2029]")

// Workflow puts the flaketrap action around the steps of a GitHub workflow
// that run tests. It changes only these steps and keeps the rest of the file
// as it is, with comments and line endings. used reports that the workflow
// already has the action.
func Workflow(src []byte, opt Options) (out []byte, steps []Step, used bool, err error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, nil, false, fmt.Errorf("read workflow: %w", err)
	}
	if len(doc.Content) == 0 {
		return src, nil, false, nil
	}
	if oddBreak.Match(bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))) {
		return nil, nil, false, errors.New("it has unusual line breaks")
	}
	root := doc.Content[0]
	lines := strings.Split(string(src), "\n")
	type edit struct {
		from, to int // lines, from 0, to is not part of it
		with     []string
	}
	var (
		edits []edit
		nodes []*yaml.Node // of steps
		of    []*yaml.Node // the jobs of nodes
	)
	jobs := value(root, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return src, nil, false, nil
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		id, job := jobs.Content[i].Value, jobs.Content[i+1]
		list := value(job, "steps")
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for _, step := range list.Content {
			if strings.HasPrefix(strings.ToLower(text(step, "uses")), action) {
				used = true
			}
			run := value(step, "run")
			if run == nil || run.Kind != yaml.ScalarNode {
				continue
			}
			var scripts map[string]string
			if dir := setting(root, job, step, "working-directory"); opt.Scripts != nil && !strings.Contains(dir, "${{") {
				scripts = opt.Scripts(dir)
			}
			if s, ok := testStep(run.Value, scripts); ok {
				s.Job, s.Line, s.CanComment = id, run.Line, canComment(root, job)
				steps, nodes, of = append(steps, s), append(nodes, step), append(of, job)
			}
		}
	}
	steps, nodes, of = oneUpload(root, steps, nodes, of)
	var known []*Step
	for i := range steps {
		if steps[i].Runner != "" {
			known = append(known, &steps[i])
		}
	}
	name(known, opt.Name)
	if used {
		return src, steps, true, nil
	}
	for n := range steps {
		s, step, job := &steps[n], nodes[n], of[n]
		shell := setting(root, job, step, "shell")
		run := text(step, "run")
		windows := onWindows(job)
		legs, named := variant(job)
		switch {
		case s.Reason != "":
		case hasAlias(&doc):
			s.Reason = "the workflow reuses parts of itself with YAML anchors, which this command does not follow"
		case usesInputs(root, job):
			s.Reason = "other workflows call this one with inputs, and the results of different inputs must stay apart; add them as the variant"
		case value(job, "container") != nil:
			s.Reason = "the job runs in a container, and the action needs bash, curl and gh there"
		case !named:
			s.Reason = "its matrix has values that this command cannot name, and the results of the legs must stay apart"
		case step.Style&yaml.FlowStyle != 0:
			s.Reason = "it is written in one line with braces"
		case s.Upload && opt.Server == "":
			s.Reason = "its reports can only go to a server; name one with -server"
		case s.Upload:
		case shell != "" && shell != "bash":
			s.Reason = "it runs in the shell " + shell + ", and the action uses bash"
		case windows && shell == "" && (strings.ContainsAny(strings.TrimSpace(run), "\n$`\\") || s.Runner == "dotnet"):
			s.Reason = "it runs in PowerShell on Windows, and the action uses bash"
		case text(step, "id") != "" && strings.Contains(run, "GITHUB_OUTPUT"):
			s.Reason = "it sets outputs, which the action does not pass on"
		case hasToken(root, job, step):
			s.Reason = "it gets a GitHub token in its environment, which the action keeps from tests"
		}
		if s.Reason != "" {
			continue
		}
		in := inputs{Step: *s, opt: opt, variant: legs, dir: setting(root, job, step, "working-directory")}
		if s.Upload {
			at := after(step, lines)
			in.indent = step.Column - 1
			with := in.lines()
			// step.Column is that of the first key, behind the dash.
			dash := strings.LastIndexByte(lines[step.Line-1][:step.Column-1], '-')
			if dash < 0 {
				s.Reason = "it is written in a way that this command cannot change"
				continue
			}
			with[0] = lines[step.Line-1][:step.Column-1] + with[0][in.indent:]
			if strings.HasSuffix(lines[step.Line-1], "\r") {
				for i := range with {
					with[i] += "\r"
				}
			}
			edits = append(edits, edit{at, at, with})
			continue
		}
		if strings.Contains(s.Command, "\n") {
			// GitHub ends a step at the first command that fails; the action
			// leaves that to the command.
			in.Command = map[bool]string{false: "set -e\n", true: "set -eo pipefail\n"}[shell == "bash"] + s.Command
		}
		var own []edit
		// The last two belong to steps with a command only.
		for _, k := range []string{"run", "working-directory", "shell"} {
			key := keyNode(step, k)
			if key == nil {
				continue
			}
			from, to, ok := extent(step, k, lines)
			if !ok || k != "run" && key == step.Content[0] {
				s.Reason = "it is written in a way that this command cannot change"
				break
			}
			e := edit{from: from, to: to}
			if k == "run" {
				in.indent = key.Column - 1
				e.with = in.lines()
				// The key can stand behind the dash of the list.
				e.with[0] = lines[from][:in.indent] + e.with[0][in.indent:]
				if strings.HasSuffix(lines[from], "\r") {
					for i := range e.with {
						e.with[i] += "\r"
					}
				}
			}
			own = append(own, e)
		}
		if s.Reason == "" {
			edits = append(edits, own...)
		}
	}
	slices.SortStableFunc(edits, func(a, b edit) int {
		// A step is added before the line that another edit replaces.
		return cmp.Or(b.from-a.from, b.to-a.to)
	})
	for _, e := range edits {
		lines = slices.Replace(lines, e.from, e.to, e.with...)
	}
	out = []byte(strings.Join(lines, "\n"))
	if err := onlySteps(src, out); err != nil {
		return nil, nil, false, err
	}
	return out, steps, false, nil
}

// oneUpload keeps only the last of the steps of a job whose reports are in the
// same place. An upload for each would find the reports of the ones before too.
func oneUpload(root *yaml.Node, steps []Step, nodes, of []*yaml.Node) ([]Step, []*yaml.Node, []*yaml.Node) {
	type place struct {
		job        *yaml.Node
		dir, junit string
	}
	seen := map[place]bool{}
	for i := len(steps) - 1; i >= 0; i-- {
		if !steps[i].Upload || steps[i].Reason != "" {
			continue
		}
		p := place{of[i], setting(root, of[i], nodes[i], "working-directory"), steps[i].JUnit}
		if seen[p] {
			steps, nodes, of = slices.Delete(steps, i, i+1), slices.Delete(nodes, i, i+1), slices.Delete(of, i, i+1)
		}
		seen[p] = true
	}
	return steps, nodes, of
}

func hasAlias(n *yaml.Node) bool {
	return n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, hasAlias)
}

var input = regexp.MustCompile(`\$\{\{[^}]*\binputs\b`)

// usesInputs reports whether other workflows can call this one, and the job
// depends on what they pass.
func usesInputs(root, job *yaml.Node) bool {
	on := value(root, "on")
	if on == nil || on.Value != "workflow_call" && value(on, "workflow_call") == nil &&
		!slices.ContainsFunc(on.Content, func(n *yaml.Node) bool { return n.Value == "workflow_call" }) {
		return false
	}
	var uses func(n *yaml.Node) bool
	uses = func(n *yaml.Node) bool { return input.MatchString(n.Value) || slices.ContainsFunc(n.Content, uses) }
	return uses(job)
}

// name gives each step a suite of its own.
func name(steps []*Step, workflow string) {
	seen := map[string]int{}
	for i := range steps {
		s := steps[i]
		s.Suite = workflow
		if len(steps) > 1 {
			// "test" and "test-unit" make "test-unit".
			if s.Suite = s.Job; s.Job != workflow && !strings.HasPrefix(s.Job, workflow+"-") {
				s.Suite = workflow + "-" + s.Job
			}
			if n := slices.IndexFunc(steps, func(o *Step) bool { return o.Job == s.Job }); n != i || i+1 < len(steps) && steps[i+1].Job == s.Job {
				s.Suite += "-" + s.Runner
			}
		}
		if seen[s.Suite]++; seen[s.Suite] > 1 {
			s.Suite += fmt.Sprintf("-%d", seen[s.Suite])
		}
	}
}

// setting is a key of a step that a job or the workflow can set for all steps.
func setting(root, job, step *yaml.Node, key string) string {
	for _, v := range []string{text(step, key), defaults(job, key), defaults(root, key)} {
		if v != "" {
			return v
		}
	}
	return ""
}

func canComment(root, job *yaml.Node) bool {
	p := value(job, "permissions")
	if p == nil {
		p = value(root, "permissions")
	}
	return p != nil && (p.Value == "write-all" || text(p, "pull-requests") == "write")
}

func onWindows(job *yaml.Node) bool {
	var has func(n *yaml.Node, s string) bool
	has = func(n *yaml.Node, s string) bool {
		return n != nil && (strings.Contains(strings.ToLower(n.Value), s) ||
			slices.ContainsFunc(n.Content, func(c *yaml.Node) bool { return has(c, s) }))
	}
	on := value(job, "runs-on")
	return has(on, "windows") || has(on, "matrix") && has(value(job, "strategy"), "windows")
}

// Commands finds the test commands in the configuration of another CI.
func Commands(src []byte, scripts map[string]string) ([]Step, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	var steps []Step
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			for i, l := range strings.Split(n.Value, "\n") {
				if p, ok := ForCommand(l, scripts); ok {
					s := Step{Line: n.Line, Plan: p}
					if n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
						s.Line += i + 1
					}
					if p.Command == "" {
						s.Reason, s.Command = cmp.Or(p.Why, partOfMore), strings.TrimSpace(l)
					}
					steps = append(steps, s)
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
	return steps, nil
}

// after returns the line behind a step, from 0.
func after(step *yaml.Node, lines []string) int {
	to := step.Line
	for ; to < len(lines); to++ {
		l := strings.TrimRight(lines[to], " \r")
		if l != "" && len(l)-len(strings.TrimLeft(l, " ")) < step.Column-1 {
			break
		}
	}
	for to > step.Line && strings.TrimSpace(lines[to-1]) == "" {
		to--
	}
	return to
}

// hasToken reports whether the environment of a step has a variable that
// "flaketrap run" removes.
func hasToken(nodes ...*yaml.Node) bool {
	return slices.ContainsFunc(nodes, func(n *yaml.Node) bool {
		vars := value(n, "env")
		return text(vars, "GITHUB_TOKEN") != "" || text(vars, "GH_TOKEN") != ""
	})
}

var loop = regexp.MustCompile(`^\s*(?:for|while|until)\b`)

// testStep looks for the test command in a script.
func testStep(run string, scripts map[string]string) (Step, bool) {
	var (
		s     Step
		found int
		lines = strings.Split(strings.TrimRight(run, "\n"), "\n")
	)
	for i, l := range lines {
		if d := strings.TrimSpace(l); found == 0 && (strings.HasPrefix(d, "cd ") || strings.HasPrefix(d, "pushd ")) {
			s.Reason = "it changes the directory; use working-directory for that"
		}
		p, ok := ForCommand(l, scripts)
		if !ok {
			if d := strings.TrimSpace(l); found == 1 && s.Reason == "" && !s.Upload && d != "" && !strings.HasPrefix(d, "#") {
				// The script ends at a failure, also when it is muted.
				s.Reason = "commands follow the tests, and a muted failure would skip them; give them a step of their own"
			}
			continue
		}
		if found++; found > 1 {
			s.Reason = "it runs several test commands; give each a step and a suite of its own"
			continue
		}
		s.Plan = p
		if p.Upload {
			// The working directory does not matter for the pattern.
			s.Reason = ""
			if slices.ContainsFunc(lines, loop.MatchString) {
				s.Reason = "it runs the tests in a loop"
			}
			continue
		}
		switch {
		case s.Reason != "":
		case p.Command == "" || i > 0 && strings.HasSuffix(strings.TrimSpace(lines[i-1]), `\`):
			s.Reason = cmp.Or(p.Why, partOfMore)
		default:
			space := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
			if !strings.Contains(l, "gotestsum") && strings.Contains(p.Command, goRun) {
				p.Command = goInstall + "\n" + space + strings.Replace(p.Command, goRun, goBinary, 1)
			}
			lines[i] = space + p.Command
		}
	}
	if found == 0 {
		for _, l := range lines {
			if l = strings.TrimSpace(l); maybe.MatchString(l) {
				return Step{Plan: Plan{Command: l}, Reason: "it can run tests, with a runner that this command does not see"}, true
			}
		}
		return s, false
	}
	if s.Reason == "" && !s.Upload {
		s.Command = strings.Join(lines, "\n")
	} else {
		s.Command = strings.TrimRight(run, "\n")
	}
	return s, true
}

// inputs is a step with the action.
type inputs struct {
	Step
	opt          Options
	variant, dir string
	indent       int
}

func (in inputs) lines() []string {
	out := []string{"uses: " + action + "@v" + in.opt.Version}
	if in.Upload {
		// Forks have no token, and a server that is down must not fail the job.
		out = append(out, "if: ${{ !cancelled() && github.event.pull_request.head.repo.fork != true }}", "continue-on-error: true")
	}
	out = append(out, "with:", "  suite: "+scalar(in.Suite))
	if in.variant != "" {
		out = append(out, "  variant: "+in.variant)
	}
	if in.dir != "" {
		out = append(out, "  working-directory: "+scalar(in.dir))
	}
	out = append(out, "  junit: "+scalar(in.JUnit))
	if in.Upload {
	} else if c := strings.Split(in.Command, "\n"); len(c) > 1 {
		out = append(out, "  command: |")
		for _, l := range c {
			out = append(out, strings.TrimRight("    "+l, " "))
		}
	} else {
		out = append(out, "  command: "+scalar(in.Command))
	}
	if in.opt.Server != "" {
		out = append(out, "  server-url: "+scalar(in.opt.Server), "  token: ${{ secrets.FLAKETRAP_TOKEN }}")
	}
	return indent(out, strings.Repeat(" ", in.indent))
}

func indent(lines []string, by string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if out[i] = l; l != "" {
			out[i] = by + l
		}
	}
	return out
}

// scalar quotes s for YAML if needed.
func scalar(s string) string {
	b, err := yaml.Marshal(s)
	if err != nil || strings.Contains(strings.TrimSuffix(string(b), "\n"), "\n") {
		return fmt.Sprintf("%q", s)
	}
	return strings.TrimSuffix(string(b), "\n")
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][\w-]*$`)

// variant names the legs of a matrix, so that each is scored on its own: a test
// that fails in one leg only would look flaky otherwise. It returns false if it
// cannot tell all legs apart.
func variant(job *yaml.Node) (name string, ok bool) {
	matrix := value(value(job, "strategy"), "matrix")
	if matrix == nil {
		return "", true
	}
	if matrix.Kind != yaml.MappingNode {
		return "", false
	}
	var parts []string
	// add names the values of a key, which are texts, or objects of texts.
	var add func(key string, values []*yaml.Node, deep bool) bool
	add = func(key string, values []*yaml.Node, deep bool) bool {
		for _, v := range values {
			switch {
			case v.Kind == yaml.ScalarNode:
				if p := "${{ matrix." + key + " }}"; !slices.Contains(parts, p) {
					parts = append(parts, p)
				}
			case v.Kind == yaml.MappingNode && !deep:
				for i := 0; i+1 < len(v.Content); i += 2 {
					if k := v.Content[i].Value; !plainKey.MatchString(k) || !add(key+"."+k, v.Content[i+1:i+2], true) {
						return false
					}
				}
			default:
				return false
			}
		}
		return true
	}
	for i := 0; i+1 < len(matrix.Content); i += 2 {
		k, v := matrix.Content[i].Value, matrix.Content[i+1]
		if k == "exclude" {
			continue
		}
		if v.Kind != yaml.SequenceNode {
			return "", false
		}
		if k != "include" {
			if !plainKey.MatchString(k) || !add(k, v.Content, false) {
				return "", false
			}
			continue
		}
		for _, leg := range v.Content {
			if leg.Kind != yaml.MappingNode {
				return "", false
			}
			for i := 0; i+1 < len(leg.Content); i += 2 {
				if k := leg.Content[i].Value; !plainKey.MatchString(k) || !add(k, leg.Content[i+1:i+2], false) {
					return "", false
				}
			}
		}
	}
	return strings.Join(parts, "-"), true
}

// extent returns the lines of a key and its value in a step.
func extent(step *yaml.Node, key string, lines []string) (from, to int, ok bool) {
	k, v := keyNode(step, key), value(step, key)
	from = k.Line - 1
	to = from + 1
	block := v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
	if v.Line != k.Line || v.Anchor != "" || v.Kind != yaml.ScalarNode || !block && v.LineComment != "" {
		return 0, 0, false
	}
	for ; to < len(lines); to++ {
		l := strings.TrimRight(lines[to], " \r")
		if l != "" && len(l)-len(strings.TrimLeft(l, " ")) < k.Column {
			break
		}
	}
	for to > from+1 && strings.TrimSpace(lines[to-1]) == "" {
		to--
	}
	// Other scalars that go over several lines are too rare to understand.
	return from, to, block || to == from+1
}

// onlySteps makes sure that the change touched nothing but steps.
func onlySteps(before, after []byte) error {
	var a, b map[string]any
	if err := yaml.Unmarshal(before, &a); err != nil {
		return err
	}
	if err := yaml.Unmarshal(after, &b); err != nil {
		return fmt.Errorf("the changed workflow would not be valid: %w", err)
	}
	ja, _ := a["jobs"].(map[string]any)
	jb, _ := b["jobs"].(map[string]any)
	bad := errors.New("the change would touch other parts of the workflow")
	for id := range ja {
		x, _ := ja[id].(map[string]any)
		y, _ := jb[id].(map[string]any)
		sx, _ := x["steps"].([]any)
		sy, _ := y["steps"].([]any)
		sy = slices.DeleteFunc(sy, isUpload)
		if len(sx) != len(sy) {
			return bad
		}
		for i := range sx {
			p, _ := sx[i].(map[string]any)
			q, _ := sy[i].(map[string]any)
			if reflect.DeepEqual(p, q) {
				continue
			}
			for _, k := range []string{"run", "working-directory", "shell"} {
				delete(p, k)
			}
			delete(q, "uses")
			delete(q, "with")
			if !reflect.DeepEqual(p, q) {
				return bad
			}
		}
		delete(x, "steps")
		delete(y, "steps")
	}
	if !reflect.DeepEqual(a, b) {
		return bad
	}
	return nil
}

// isUpload recognizes an added step. The action was not there before.
func isUpload(step any) bool {
	s, _ := step.(map[string]any)
	uses, _ := s["uses"].(string)
	with, _ := s["with"].(map[string]any)
	return strings.HasPrefix(uses, action) && with != nil && with["command"] == nil
}

func keyNode(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i]
		}
	}
	return nil
}

func value(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func text(m *yaml.Node, key string) string {
	if v := value(m, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

func defaults(m *yaml.Node, key string) string { return text(value(value(m, "defaults"), "run"), key) }

// Diff shows the lines that differ, with some lines around them.
func Diff(before, after []byte) string {
	a, b := strings.Split(string(before), "\n"), strings.Split(string(after), "\n")
	const around = 3
	// Only the part from the first to the last change is compared.
	start, end := 0, 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	for end < min(len(a), len(b))-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	start, end = max(0, start-around), max(0, end-around)
	a, b = a[start:len(a)-end], b[start:len(b)-end]
	// The longest common subsequence; workflows are short.
	n, m := len(a), len(b)
	common := make([][]int, n+1)
	for i := range common {
		common[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	type line struct {
		mark byte
		text string
	}
	var all []line
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && a[i] == b[j]:
			all = append(all, line{' ', a[i]})
			i++
			j++
		case i < n && (j == m || common[i+1][j] >= common[i][j+1]):
			all = append(all, line{'-', a[i]})
			i++
		default:
			all = append(all, line{'+', b[j]})
			j++
		}
	}
	var out strings.Builder
	last := -1
	for i, l := range all {
		near := false
		for k := max(0, i-around); k <= min(len(all)-1, i+around); k++ {
			near = near || all[k].mark != ' '
		}
		if !near {
			continue
		}
		if last >= 0 && last != i-1 {
			out.WriteString("...\n")
		}
		last = i
		out.WriteString(strings.TrimRight(string(l.mark)+" "+strings.TrimSuffix(l.text, "\r"), " ") + "\n")
	}
	return out.String()
}
