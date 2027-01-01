package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/notify"
	"github.com/invincible2511/flaketrap/internal/quarantine"
	"github.com/invincible2511/flaketrap/internal/server"
	"github.com/invincible2511/flaketrap/internal/store"
)

// dbFlag adds -db. note, if any, ends its description.
func (a *app) dbFlag(fs *flag.FlagSet, note string) *string {
	db := envOr(a.getenv, "FLAKETRAP_DB", "flaketrap.db")
	fs.Var((*dbValue)(&db), "db", "SQLite file or postgres:// URL of the `database` (env FLAKETRAP_DB)"+note)
	return &db
}

// dbValue is a string flag that never prints a database password, which -h
// would do for a default from the environment.
type dbValue string

func (v *dbValue) String() string { return store.Redact(string(*v)) }

func (v *dbValue) Set(s string) error {
	*v = dbValue(s)
	return nil
}

func (a *app) migrate(ctx context.Context, args []string) error {
	fs := a.newFlagSet("migrate", `migrate [flags]
       flaketrap migrate -from flaketrap.db -db postgres://...

Creates the database or applies pending schema migrations. Every command
does this on open; migrate does only that, for deploy scripts.

With -from it also copies a SQLite file into an empty PostgreSQL database:
results, test states, quarantine, tokens and sign-ins. Stop the server
first, or uploads it accepts during the copy are missing afterwards. The
data in the file stays as it is.`)
	db := a.dbFlag(fs, "")
	from := fs.String("from", "", "SQLite `file` to copy into the PostgreSQL database -db")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *from != "" {
		return a.copyDatabase(ctx, *from, *db)
	}
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	fmt.Fprintf(a.stdout, "database %s is up to date\n", store.Redact(*db))
	return nil
}

func (a *app) copyDatabase(ctx context.Context, from, to string) error {
	if store.IsPostgres(from) {
		return usagef("migrate: -from takes a SQLite file")
	}
	if !store.IsPostgres(to) {
		return usagef("migrate: -from needs a postgres:// URL in -db or FLAKETRAP_DB")
	}
	err := store.Copy(ctx, from, to, func(table string, rows int64) {
		fmt.Fprintf(a.stderr, "%-20s %d rows\n", table, rows)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "copied %s to %s; start the server with the new -db\n", from, store.Redact(to))
	return nil
}

func (a *app) token(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usagef("token: want create, list, revoke or signout")
	}
	sub, rest := args[0], args[1:]
	fs := a.newFlagSet("token "+sub, `token create -scope ingest|read|admin [-repo OWNER/NAME] [-name NAME]
       flaketrap token list
       flaketrap token revoke ID
       flaketrap token signout ID

Manages API tokens in the server's database. Ingest tokens upload runs and
read the quarantine list of one repository; read tokens see everything;
admin tokens can also change quarantine. A new token is printed once.
revoke disables a token and signs out every browser that used it; signout
only does the latter.`)
	db := a.dbFlag(fs, "")
	if isHelp(sub) {
		fs.Usage()
		return flag.ErrHelp
	}
	var scope, repo, name *string
	if sub == "create" {
		scope = fs.String("scope", "", "token `scope`: ingest, read or admin (required)")
		repo = fs.String("repo", "", "repository `owner/name`; required for ingest tokens")
		name = fs.String("name", "", "`label` shown in token list")
	}
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	switch sub {
	case "create", "list", "revoke", "signout":
	default:
		return usagef("token: unknown subcommand %q (want create, list, revoke or signout)", sub)
	}
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	switch sub {
	case "create":
		if *scope == "" {
			return usagef("token create: -scope is required")
		}
		secret, t, err := st.CreateToken(ctx, *name, *scope, *repo, a.now())
		if err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, secret)
		fmt.Fprintf(a.stderr, "token %d created (%s%s); it is shown only once\n", t.ID, t.Scope, repoSuffix(t.Repo))
	case "list":
		toks, err := st.Tokens(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tSCOPE\tREPO\tCREATED\tLAST USED\tREVOKED")
		for _, t := range toks {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, dash(t.Name), t.Scope, dash(t.Repo),
				day(t.CreatedAt), day(t.LastUsedAt), day(t.RevokedAt))
		}
		return tw.Flush()
	case "revoke", "signout":
		if fs.NArg() != 1 {
			return usagef("token %s: want one token ID", sub)
		}
		id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil {
			return usagef("token %s: want the numeric ID that token list shows", sub)
		}
		if sub == "signout" {
			if _, err := st.EndSessions(ctx, id); err != nil {
				return err
			}
			fmt.Fprintf(a.stdout, "every browser using token %d is signed out\n", id)
			return nil
		}
		if err := st.RevokeToken(ctx, id, a.now()); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "token %d revoked\n", id)
	}
	return nil
}

func isHelp(arg string) bool {
	switch arg {
	case "-h", "-help", "--help", "help":
		return true
	}
	return false
}

func repoSuffix(repo string) string {
	if repo == "" {
		return ""
	}
	return " for " + repo
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func day(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

func (a *app) quarantineCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usagef("quarantine: want list, add, rm or export")
	}
	sub, rest := args[0], args[1:]
	fs := a.newFlagSet("quarantine "+sub, `quarantine list [-suite NAME]
       flaketrap quarantine add -suite NAME -key KEY [-mode mute-known|mute|skip] [-reason TEXT] [-owner WHO] [-days N]
       flaketrap quarantine rm -suite NAME -key KEY
       flaketrap quarantine export -suite NAME [-format yaml|go-skip|pytest|jest|vitest|playwright|surefire|gradle|dotnet|rspec] [-o FILE]

Manages quarantine in a local database, or on a server with -server (add
and rm need an admin token). KEY is the test key that report prints.

-mode mute-known, the default, mutes only errors the test is known for: those
on record when you quarantine it, and those it later fails with on a commit
where it also passes. A new error breaks the build. -mode mute mutes every
failure. -mode skip does too, and lists the test in the skip formats.

export -format yaml writes the file "flaketrap run" reads when the server
is unreachable; commit it as .flaketrap/quarantine.yaml. The other formats
print skip arguments for that runner, for tests quarantined with -mode
skip (or every muted test with -all). BROKEN tests are never exported.`)
	var (
		db      = a.dbFlag(fs, "")
		srv     = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` (env FLAKETRAP_SERVER)")
		tok     = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		repo    = fs.String("repo", "", "repository `owner/name`, when a suite name exists in several")
		suite   = fs.String("suite", "", "suite `name`")
		key     = fs.String("key", "", "test `key`")
		mode    = fs.String("mode", store.ModeMuteKnown, "`mode`: mute-known, mute or skip")
		reason  = fs.String("reason", "", "why the test is quarantined")
		owner   = fs.String("owner", "", "who will fix it, for example @team")
		days    = fs.Int("days", 28, "quarantine for this many `days`; 0 means no expiry")
		format  = fs.String("format", "yaml", "export `format`")
		out     = fs.String("o", "", "write the export to this `file` instead of stdout")
		all     = fs.Bool("all", false, "export: include tests of the other modes in skip formats")
		expired = fs.Bool("expired", false, "list: include expired entries")
	)
	if isHelp(sub) {
		fs.Usage()
		return flag.ErrHelp
	}
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	q, err := a.quarantineBackend(ctx, *srv, *tok, *db)
	if err != nil {
		return err
	}
	defer q.close()
	ref := store.TestRef{Repo: *repo, Suite: *suite, Key: *key}
	now := a.now()

	switch sub {
	case "list":
		entries, err := q.list(ctx, *repo, *suite, *expired)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			fmt.Fprintln(a.stdout, "No tests are quarantined.")
			return nil
		}
		tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SUITE\tTEST\tMODE\tSOURCE\tSTATE\tEXPIRES\tOWNER\tREASON")
		for _, e := range entries {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Suite, e.Key, e.Mode, e.Source, dash(string(e.State)),
				day(e.ExpiresAt), dash(e.Owner), e.Reason)
		}
		return tw.Flush()
	case "add":
		if ref.Suite == "" || ref.Key == "" {
			return usagef("quarantine add: -suite and -key are required")
		}
		if !store.ValidMode(*mode) {
			return usagef("quarantine add: -mode must be mute-known, mute or skip")
		}
		if *days < 0 {
			return usagef("quarantine add: -days must not be negative")
		}
		var expires time.Time
		if *days > 0 {
			expires = now.AddDate(0, 0, *days)
		}
		if err := q.add(ctx, ref, *mode, *reason, *owner, expires, now); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "quarantined %s (%s)\n", ref.Key, *mode)
		if *mode != store.ModeMuteKnown {
			return nil
		}
		entries, err := q.list(ctx, *repo, *suite, false)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Key == ref.Key && len(e.KnownFailures) == 0 {
				fmt.Fprintln(a.stderr, "flaketrap: no failure of this test is on record, so nothing is muted yet; -mode mute mutes every failure")
			}
		}
	case "rm":
		if ref.Suite == "" || ref.Key == "" {
			return usagef("quarantine rm: -suite and -key are required")
		}
		if err := q.rm(ctx, ref, now); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "removed %s from quarantine\n", ref.Key)
	case "export":
		if ref.Suite == "" {
			return usagef("quarantine export: -suite is required")
		}
		entries, err := q.list(ctx, *repo, *suite, false)
		if err != nil {
			return err
		}
		// Render first: a bad -format must not truncate the committed file.
		var buf bytes.Buffer
		if *format == "yaml" {
			err = quarantine.Write(&buf, quarantine.FromEntries(ref.Suite, entries))
		} else {
			if !*all {
				var skips []store.QuarantineEntry
				for _, e := range entries {
					if e.Mode == store.ModeSkip {
						skips = append(skips, e)
					}
				}
				entries = skips
			}
			err = quarantine.Export(&buf, *format, entries)
		}
		if err != nil {
			return err
		}
		if *out == "" {
			_, err = a.stdout.Write(buf.Bytes())
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(*out, buf.Bytes(), 0o644)
	default:
		return usagef("quarantine: unknown subcommand %q (want list, add, rm or export)", sub)
	}
	return nil
}

// quarantineBackend is a local database or a server.
type quarantineBackend struct {
	list  func(ctx context.Context, repo, suite string, expired bool) ([]store.QuarantineEntry, error)
	add   func(ctx context.Context, ref store.TestRef, mode, reason, owner string, expires, now time.Time) error
	rm    func(ctx context.Context, ref store.TestRef, now time.Time) error
	close func()
}

func (a *app) quarantineBackend(ctx context.Context, srv, tok, db string) (*quarantineBackend, error) {
	if srv != "" {
		c := a.client(srv, tok)
		return &quarantineBackend{
			list: func(ctx context.Context, repo, suite string, expired bool) ([]store.QuarantineEntry, error) {
				if expired {
					return nil, usagef("quarantine list: -expired works only with a local database")
				}
				return c.Quarantine(ctx, repo, suite)
			},
			add: func(ctx context.Context, ref store.TestRef, mode, reason, owner string, expires, _ time.Time) error {
				return c.AddQuarantine(ctx, api.QuarantineRequest{Repo: ref.Repo, Suite: ref.Suite, Key: ref.Key,
					Mode: mode, Reason: reason, Owner: owner, ExpiresAt: expires})
			},
			rm:    func(ctx context.Context, ref store.TestRef, _ time.Time) error { return c.RemoveQuarantine(ctx, ref) },
			close: func() {},
		}, nil
	}
	st, err := store.Open(ctx, db)
	if err != nil {
		return nil, err
	}
	actor := "cli:" + envOr(a.getenv, "USER", envOr(a.getenv, "USERNAME", "unknown"))
	return &quarantineBackend{
		list: func(ctx context.Context, repo, suite string, expired bool) ([]store.QuarantineEntry, error) {
			return st.QuarantineList(ctx, store.QuarantineFilter{Repo: repo, Suite: suite, Expired: expired}, a.now())
		},
		add: func(ctx context.Context, ref store.TestRef, mode, reason, owner string, expires, now time.Time) error {
			return st.Quarantine(ctx, store.QuarantineRequest{TestRef: ref, Mode: mode, Source: store.SourceManual,
				Reason: reason, Owner: owner, ExpiresAt: expires, Actor: actor}, now)
		},
		rm: func(ctx context.Context, ref store.TestRef, now time.Time) error {
			return st.Unquarantine(ctx, ref, actor, now)
		},
		close: func() { st.Close() },
	}, nil
}

func (a *app) serve(ctx context.Context, args []string) error {
	fs := a.newFlagSet("serve", `serve [flags]

Serves the HTTP API (/api/v1), the web UI, /healthz and /metrics, and
re-scores uploaded runs in the background. Create tokens first with
"flaketrap token create". Put TLS in front of it (a reverse proxy or load
balancer); tokens travel in headers and cookies.

With -slack-webhook or -webhook-url it announces tests that become FLAKY or
BROKEN, quarantines that ended or are about to expire, and suites with too many
FLAKY tests to auto-quarantine.`)
	var (
		db        = a.dbFlag(fs, "")
		addr      = fs.String("addr", envOr(a.getenv, "FLAKETRAP_ADDR", ":8080"), "listen `address` (env FLAKETRAP_ADDR)")
		protected = fs.String("protected", "main,master", "comma-separated protected branch `patterns`")
		every     = fs.Duration("rescore-every", time.Minute, "how often new uploads are scored")
		full      = fs.Duration("full-rescore-every", time.Hour, "how often every test is re-scored")
		retention = fs.Duration("retention", 30*24*time.Hour, "how long raw results are kept")
		autoQ     = fs.Bool("auto-quarantine", false, "quarantine FLAKY tests automatically for 28 days, at most 2% of a suite or 50 tests")
		endQ      = fs.Bool("end-quarantine", true, "take tests out of quarantine once they are stable")
		rate      = fs.Float64("rate", 10, "requests per second allowed per token")
		burst     = fs.Int("burst", 60, "request burst allowed per token")
		openUI    = fs.Bool("open-ui", false, "serve the UI without a token, for deployments behind an SSO proxy")
		maxUpload = fs.Int64("max-upload-mb", 50, "largest compressed upload in `MB`")
		slack     = fs.String("slack-webhook", "", "Slack incoming webhook `URL` (default env FLAKETRAP_SLACK_WEBHOOK)")
		hook      = fs.String("webhook-url", "", "`URL` that receives events as signed JSON (default env FLAKETRAP_WEBHOOK_URL)")
		hookKey   = fs.String("webhook-secret", "", "`secret` that signs webhook requests; required with -webhook-url (default env FLAKETRAP_WEBHOOK_SECRET)")
		remind    = fs.Duration("remind-before", 3*24*time.Hour, "how long before a quarantine expires to announce it; 0 turns it off")
		publicURL = fs.String("public-url", envOr(a.getenv, "FLAKETRAP_PUBLIC_URL", ""), "`URL` of the web UI, for links in notifications (env FLAKETRAP_PUBLIC_URL)")
		strip     listFlag
		redact    listFlag
	)
	fs.Var(&strip, "strip", "extra `regexp` removed from test names (repeatable)")
	fs.Var(&redact, "redact", "extra `regexp` redacted from failure messages (repeatable)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		// Not echoed: flags after a stray argument land here, secrets included.
		return usagef("serve: takes no arguments, got %d; write bool flags as -open-ui or -open-ui=true", fs.NArg())
	}
	if *remind < 0 || *remind > 28*24*time.Hour {
		return usagef("serve: -remind-before must be between 0 and 672h (28 days)")
	}
	if *publicURL != "" && notify.CheckURL(*publicURL) != nil {
		return usagef("serve: -public-url: want an http or https URL")
	}
	sinks, err := a.sinks(*slack, *hook, *hookKey)
	if err != nil {
		return err
	}
	opt, err := parseOptions(strip, redact)
	if err != nil {
		return err
	}
	if os.Getenv("GOGC") == "" {
		// Little is in use at a time, so cleaning up twice as often costs almost
		// nothing, and saves about 8 MB while uploads arrive.
		debug.SetGCPercent(50)
	}
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	srv, err := server.New(server.Config{
		Store: st, Protected: store.ProtectedBranches(splitList(*protected)), Parse: opt, Log: a.log,
		RescoreEvery: *every, FullRescoreEvery: *full, Retention: *retention, AutoQuarantine: *autoQ, EndQuarantine: *endQ,
		RatePerSecond: *rate, Burst: *burst, OpenUI: *openUI, MaxUploadBytes: *maxUpload << 20,
		Sinks: sinks, RemindBefore: *remind, PublicURL: *publicURL, Version: buildVersion(),
	})
	if err != nil {
		return err
	}
	hs := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(a.log.Handler(), slog.LevelWarn),
		// Requests outlive the shutdown signal so Shutdown can drain them.
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	bg, stopBG := context.WithCancel(ctx)
	defer stopBG()
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Run(bg)
	}()
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	a.log.Info("serving", "addr", *addr, "db", store.Redact(*db))
	select {
	case err := <-errc:
		stopBG()
		<-done
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	a.log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = hs.Shutdown(shutCtx)
	stopBG()
	<-done
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: shutdown: %w", err)
	}
	return nil
}

// sinks builds the notification sinks. Their URLs and the signing secret are
// not flag defaults so -h never prints them.
func (a *app) sinks(slackURL, hookURL, hookSecret string) ([]notify.Sink, error) {
	if slackURL == "" {
		slackURL = a.getenv("FLAKETRAP_SLACK_WEBHOOK")
	}
	if hookURL == "" {
		hookURL = a.getenv("FLAKETRAP_WEBHOOK_URL")
	}
	if hookSecret == "" {
		hookSecret = a.getenv("FLAKETRAP_WEBHOOK_SECRET")
	}
	var out []notify.Sink
	if slackURL != "" {
		s, err := notify.NewSlack(slackURL)
		if err != nil {
			return nil, usagef("serve: -slack-webhook: %v", err)
		}
		out = append(out, s)
	}
	if hookURL != "" {
		w, err := notify.NewWebhook(hookURL, hookSecret, "flaketrap/"+buildVersion())
		if err != nil {
			return nil, usagef("serve: -webhook-url: %v", err)
		}
		out = append(out, w)
	}
	return out, nil
}
