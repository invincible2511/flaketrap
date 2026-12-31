// Command flaketrap detects flaky tests from JUnit XML reports.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// buildVersion falls back to the module version Go records for
// "go install ...@v0.0.1", which does not set -ldflags.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return version
}

const usage = `flaketrap finds flaky and broken tests in JUnit XML reports.

Usage:
  flaketrap <command> [flags] [args]

Commands:
  run         run a test command; exit 0 if every failure is quarantined
  verify      run a test many times to check that it is fixed
  ingest      store JUnit reports from one CI run, locally or on a server
  init        put flaketrap into your CI workflow
  import      get the reports of past GitHub Actions runs
  report      list FLAKY and BROKEN tests, or summarise one run
  quarantine  list, add, remove or export quarantined tests
  doctor      find out why something does not work
  mcp         let an AI assistant ask about flaky tests
  serve       serve the HTTP API and web UI
  token       create, list or revoke API tokens
  migrate     create or upgrade the database
  analyze     score a directory of JUnit reports without a database
  version     print the version

Run "flaketrap <command> -h" for the flags of a command.
`

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	now            func() time.Time
	log            *slog.Logger
	// ghToken asks the gh command for its login; nil in tests.
	ghToken func(ctx context.Context, host string) string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &app{
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		getenv: os.Getenv,
		now:    time.Now,
		log:    slog.New(slog.NewTextHandler(os.Stderr, nil)),

		ghToken: ghToken,
	}
	os.Exit(a.run(ctx, os.Args[1:]))
}

func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	var err error
	switch cmd, rest := args[0], args[1:]; cmd {
	case "run":
		err = a.runCmd(ctx, rest)
	case "verify":
		err = a.verify(ctx, rest)
	case "ingest":
		err = a.ingest(ctx, rest)
	case "init":
		err = a.initCmd(ctx, rest)
	case "import":
		err = a.importCmd(ctx, rest)
	case "quarantine":
		err = a.quarantineCmd(ctx, rest)
	case "serve":
		err = a.serve(ctx, rest)
	case "token":
		err = a.token(ctx, rest)
	case "migrate":
		err = a.migrate(ctx, rest)
	case "mcp":
		err = a.mcp(ctx, rest)
	case "doctor":
		err = a.doctor(ctx, rest)
	case "report":
		err = a.report(ctx, rest)
	case "analyze":
		err = a.analyze(ctx, rest)
	case "version", "-version", "--version":
		fmt.Fprintln(a.stdout, "flaketrap", buildVersion())
	case "help", "-h", "-help", "--help":
		fmt.Fprint(a.stdout, usage)
	default:
		fmt.Fprintf(a.stderr, "flaketrap: unknown command %q\n\n%s", cmd, usage)
		return exitUsage
	}
	var (
		ue usageError
		ec exitCode
	)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.As(err, &ec):
		return int(ec)
	case errors.As(err, &ue):
		fmt.Fprintf(a.stderr, "flaketrap %s\n", err)
		return exitUsage
	default:
		a.log.Error(err.Error())
		return exitError
	}
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return usageError{fmt.Sprintf(format, args...)}
}

// newFlagSet returns a FlagSet whose -h output shows synopsis and the flags.
func (a *app) newFlagSet(name, synopsis string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: flaketrap %s\n\nFlags:\n", synopsis)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlags maps flag errors other than -h to usage errors.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usagef("%s: %v", fs.Name(), err)
	}
	return nil
}

// listFlag is a repeatable string flag.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseTime(name, v string, def time.Time) (time.Time, error) {
	if v == "" {
		return def, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, usagef("-%s: want RFC 3339 time such as 2026-12-07T10:00:00Z: %v", name, err)
	}
	return t.UTC(), nil
}
