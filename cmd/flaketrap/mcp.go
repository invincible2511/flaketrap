package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/mcp"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

func (a *app) mcp(ctx context.Context, args []string) error {
	fs := a.newFlagSet("mcp", `mcp [flags]

Lets an AI assistant ask flaketrap about flaky tests, over the Model Context
Protocol on standard input and output. The assistant starts this command by
itself; you only add it to its settings. All tools only read.

With -server it passes the questions on to a flaketrap server. An assistant
that can use a remote server does not need this command: give it the address
of the server with /mcp at the end, and a read token as bearer token.
Without -server it reads the local database, after scoring it once.`)
	var (
		db        = a.dbFlag(fs, "")
		srv       = fs.String("server", a.getenv("FLAKETRAP_SERVER"), "flaketrap server `URL` (env FLAKETRAP_SERVER)")
		tok       = fs.String("token", "", "API `token` for -server (default env FLAKETRAP_TOKEN)")
		protected = fs.String("protected", "main,master", "comma-separated protected branch `patterns`, for example main,release/*")
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("mcp: takes no arguments, got %d", fs.NArg())
	}
	if *srv != "" {
		url := strings.TrimRight(*srv, "/") + "/mcp"
		return a.serveMCP(ctx, mcp.Proxy(&http.Client{Timeout: api.RequestTimeout}, url, a.tokenOr(*tok), "flaketrap/"+buildVersion()))
	}
	// The assistant starts this in a directory that nobody sees, and opening
	// a database creates it: a wrong path would look like a project without
	// flaky tests.
	if !strings.Contains(*db, "://") {
		if _, err := os.Stat(*db); err != nil {
			return fmt.Errorf("mcp: no database: %w; use -db with the full path, or -server", err)
		}
	}
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
		now := a.now().UTC()
		if _, err := st.Rescore(ctx, now, score.DefaultConfig(), store.ProtectedBranches(splitList(*protected))); err != nil {
			return err
		}
		if err := st.UpdateCosts(ctx, now, score.DefaultConfig().Window, nil); err != nil {
			return err
		}
		return st.FindErrorIDs(ctx)
	}); err != nil {
		return err
	}
	h := &mcp.Server{Store: st, Version: buildVersion(), Now: func() time.Time { return a.now().UTC() },
		Failed: func(err error) { a.log.Error("MCP request failed", "err", err) }}
	return a.serveMCP(ctx, h.Local)
}

func (a *app) serveMCP(ctx context.Context, h mcp.Handler) error {
	done := make(chan error, 1)
	go func() { done <- mcp.ServeLines(ctx, a.stdin, a.stdout, h) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Reading standard input cannot be interrupted.
		return nil
	}
}
