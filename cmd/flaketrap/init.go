package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/invincible2511/flaketrap/internal/setup"
)

const site = "https://invincible2511.github.io/flaketrap/"

var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// otherCI are the systems that init only gives advice for.
var otherCI = []struct{ file, name, page string }{
	{".gitlab-ci.yml", "GitLab CI", "ci/gitlab-ci/"},
	{".circleci/config.yml", "CircleCI", "ci/circleci/"},
	{".buildkite/pipeline.yml", "Buildkite", "ci/buildkite/"},
}

func (a *app) initCmd(ctx context.Context, args []string) error {
	flags := a.newFlagSet("init", `init [flags] [WORKFLOW...]

Connects a repository to flaketrap: finds the steps of your GitHub workflows
that run tests, and puts the flaketrap action around them. It only shows the
change, until you add -write. Name workflow files, for example ci.yml, to
leave the others alone.

It knows Go, pytest, Jest, Vitest, Playwright, Cypress, RSpec, .NET, Maven and
Gradle. The last two do more than run tests, so their step stays as it is, and
another one after it uploads the reports. A step that it cannot change safely
stays as it is, and you see why.
For GitLab CI, CircleCI and Buildkite it shows the commands to use.`)
	var (
		srv   = flags.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` that the CI can reach (env FLAKETRAP_SERVER)")
		write = flags.Bool("write", false, "change the workflow files")
		dir   = flags.String("dir", "", "`directory` of the repository (default the one you are in)")
		vers  = flags.String("action-version", "", "`release` of the action to use (default the version of this command)")
	)
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *vers = strings.TrimPrefix(*vers, "v"); *vers == "" {
		*vers = buildVersion()
	}
	if !releaseVersion.MatchString(*vers) {
		return usagef("init: %q is not a release; name one with -action-version, for example 0.0.6", *vers)
	}
	if *srv != "" {
		if u, err := url.Parse(*srv); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil {
			return usagef("init: -server must look like https://flaketrap.example.com")
		}
	}
	if *dir == "" {
		*dir = "."
		if top, err := git(ctx, "rev-parse", "--show-toplevel"); err == nil {
			*dir = strings.TrimSpace(top)
		}
	}
	in := &initializer{app: a, dir: *dir, opt: setup.Options{Version: *vers, Server: *srv, Scripts: packageScripts(*dir)}}
	if err := in.workflows(flags.Args()); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		if err := in.others(); err != nil {
			return err
		}
	}
	if in.found == 0 {
		if in.unknown {
			in.say("If these run your tests, let them write JUnit XML reports, and put flaketrap around them:\n%srunners/other/\n%sci/github-actions/", site, site)
			return exitCode(exitError)
		}
		if !in.used {
			in.say("Found no step that runs tests with a runner that this command knows.\nTo add flaketrap by hand: %sci/github-actions/", site)
			return exitCode(exitError)
		}
		return nil
	}
	if *write {
		for _, c := range in.changes {
			if err := os.WriteFile(c.path, c.after, c.mode); err != nil {
				return err
			}
		}
	}
	in.next(ctx, *write)
	return nil
}

type change struct {
	path  string
	mode  fs.FileMode
	after []byte
}

type initializer struct {
	*app
	dir     string
	opt     setup.Options
	changes []change
	// found counts the test commands.
	found   int
	used    bool
	unknown bool // a command can run tests, or not
	comment bool // a job may not comment on pull requests
	wrapped bool // flaketrap decides whether a step fails
	todo    []string
}

func (in *initializer) say(format string, args ...any) { fmt.Fprintf(in.stdout, format+"\n", args...) }

func (in *initializer) add(s setup.Step) {
	in.found++
	in.wrapped = in.wrapped || !s.Upload
	if s.Todo != "" && !slices.Contains(in.todo, s.Todo) {
		in.todo = append(in.todo, s.Todo)
	}
}

// workflows plans the change of the GitHub workflows, or of those with a name
// in only.
func (in *initializer) workflows(only []string) error {
	var files []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		// The directory is not part of the pattern, it can have brackets.
		m, err := fs.Glob(os.DirFS(in.dir), ".github/workflows/"+pattern)
		if err != nil {
			return err
		}
		files = append(files, m...)
	}
	for _, o := range only {
		if !slices.ContainsFunc(files, func(f string) bool { return filepath.Base(f) == filepath.Base(o) }) {
			return usagef("init: there is no .github/workflows/%s in %s", filepath.Base(o), in.dir)
		}
	}
	for _, f := range files {
		base := filepath.Base(f)
		if len(only) > 0 && !slices.ContainsFunc(only, func(o string) bool { return filepath.Base(o) == base }) {
			continue
		}
		path := filepath.Join(in.dir, filepath.FromSlash(f))
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		opt := in.opt
		opt.Name = strings.TrimSuffix(base, filepath.Ext(base))
		out, steps, used, err := setup.Workflow(src, opt)
		if err != nil {
			in.say("%s: left as it is: %v\n", f, err)
			continue
		}
		if used {
			in.used = true
			in.say("%s: uses flaketrap already.\n", f)
			continue
		}
		if len(steps) == 0 {
			continue
		}
		in.say("%s", f)
		for _, s := range steps {
			if s.Runner == "" {
				in.unknown = true
				in.say("  line %d, job %s: %s: %s.", s.Line, s.Job, s.Command, s.Reason)
				continue
			}
			if s.Reason != "" {
				in.found++
				in.say("  line %d, job %s: %s, left as it is: %s.", s.Line, s.Job, s.Runner, s.Reason)
				continue
			}
			in.add(s)
			in.comment = in.comment || !s.CanComment
			after := ""
			if s.Upload {
				after = "; a step after it uploads the reports"
			}
			in.say("  line %d, job %s: %s, suite %s%s", s.Line, s.Job, s.Runner, s.Suite, after)
		}
		in.say("")
		if !bytes.Equal(src, out) {
			in.say("%s", setup.Diff(src, out))
			in.changes = append(in.changes, change{path, info.Mode().Perm(), out})
		}
	}
	return nil
}

// others shows the commands for a CI whose files init does not change.
func (in *initializer) others() error {
	for _, ci := range otherCI {
		src, err := os.ReadFile(filepath.Join(in.dir, filepath.FromSlash(ci.file)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		steps, err := setup.Commands(src, in.opt.Scripts(""))
		if err != nil {
			in.say("%s: cannot read it: %v\n", ci.file, err)
			continue
		}
		if len(steps) == 0 {
			continue
		}
		in.say("%s: change these commands yourself; how to install flaketrap there: %s%s", ci.file, site, ci.page)
		for i, s := range steps {
			if s.Reason != "" {
				in.found++
				in.say("  line %d: %s: %s.", s.Line, s.Command, s.Reason)
				continue
			}
			in.add(s)
			suite := s.Runner
			if slices.ContainsFunc(steps[:i], func(o setup.Step) bool { return o.Runner == s.Runner }) {
				suite = fmt.Sprintf("%s-%d", suite, i+1)
			}
			if s.Upload {
				in.say("  line %d: after it, also when it fails:\n    flaketrap ingest -suite %s '%s'", s.Line, suite, s.JUnit)
				continue
			}
			in.say("  line %d:\n    flaketrap run -suite %s -junit '%s' -ingest -- %s", s.Line, suite, s.JUnit, s.Command)
		}
		in.say("")
	}
	return nil
}

// next says what is left to do.
func (in *initializer) next(ctx context.Context, written bool) {
	repo := "OWNER/NAME"
	if remote, err := git(ctx, "-C", in.dir, "config", "--get", "remote.origin.url"); err == nil {
		if _, r := splitRemote(remote); r != "" {
			repo = r
		}
	}
	steps := in.todo
	if in.wrapped {
		steps = append(steps, "If the settings of your test runner stop at the first failure or demand a coverage, do that in another step. "+
			"When flaketrap mutes a failure, nobody would see it.")
	}
	if in.opt.Server == "" {
		steps = append(steps, "Without -server the results are not stored, and only tests in "+
			".flaketrap/quarantine.yaml are muted. To start a server: "+site+"start/quick-start/")
	} else {
		if u, err := url.Parse(in.opt.Server); err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
			steps = append(steps, "Your CI cannot reach a server on "+u.Hostname()+". Use an address that it can reach.")
		}
		token := "Create a token on the server, and save it as the CI secret FLAKETRAP_TOKEN:\n  flaketrap token create -scope ingest -repo " + repo
		if len(in.changes) > 0 {
			token += "\n  gh secret set FLAKETRAP_TOKEN"
		}
		steps = append(steps, token)
		if len(in.changes) > 0 && in.comment {
			steps = append(steps, "For a report on each pull request, allow the job to write one. These lines replace the default permissions, so keep others that the job needs:\n"+
				"  permissions:\n    contents: read\n    pull-requests: write")
		}
	}
	if len(steps) > 0 {
		in.say("What is left for you:")
		for i, s := range steps {
			in.say("%d. %s", i+1, strings.ReplaceAll(s, "\n", "\n   "))
		}
		in.say("")
	}
	switch {
	case len(in.changes) == 0:
	case written:
		in.say("Changed %s. Look at it with git diff before you commit.", plural(len(in.changes), "file"))
	default:
		in.say("Nothing is changed yet. To change %s, run it again with -write.", plural(len(in.changes), "file"))
	}
}

// packageScripts reads the scripts of the package.json in a directory of the
// repository.
func packageScripts(root string) func(string) map[string]string {
	return func(dir string) map[string]string {
		dir = filepath.Clean(filepath.FromSlash(dir))
		if !filepath.IsLocal(dir) {
			return nil
		}
		raw, err := os.ReadFile(filepath.Join(root, dir, "package.json"))
		if err != nil {
			return nil
		}
		var p struct {
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal(raw, &p)
		return p.Scripts
	}
}
