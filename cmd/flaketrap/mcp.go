package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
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
Without -server it reads the local database, and scores new results in it
first. In a PostgreSQL database the server does that.`)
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
	prot := store.ProtectedBranches(splitList(*protected))
	h := &mcp.Server{Store: st, Version: buildVersion(), Now: func() time.Time { return a.now().UTC() }, Protected: prot,
		Failed: func(err error) { a.log.Error("MCP request failed", "err", err) }}
	// A server that shares the database can have other settings, and its
	// states must not change because an assistant starts.
	if !strings.Contains(*db, "://") {
		ctx, cancel := context.WithCancel(ctx)
		s := &localScores{score: func() error { return a.scoreNew(ctx, st, prot) }}
		defer s.wait()
		defer cancel()
		h.Refresh = s.refresh
	}
	return a.serveMCP(ctx, h.Local)
}

// scoreNew scores the database if it has results that are not scored yet.
func (a *app) scoreNew(ctx context.Context, st *store.Store, protected store.Protected) error {
	pending, err := st.PendingRuns(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	return st.WithLock(ctx, store.LockScore, func(st *store.Store) error {
		now, cfg := a.now().UTC(), score.DefaultConfig()
		if _, err := st.Rescore(ctx, now, cfg, protected); err != nil {
			return err
		}
		if err := st.UpdateCosts(ctx, now, cfg.Window, nil); err != nil {
			return err
		}
		return st.FindErrorIDs(ctx)
	})
}

// localScores runs score for one or more callers at a time. It goes on when
// a caller gives up, because a large database can take longer than a client
// waits, and the next call then finds it done.
type localScores struct {
	score func() error

	mu   sync.Mutex
	last *scoring
}

type scoring struct {
	done chan struct{}
	err  error
}

func (s *localScores) refresh(ctx context.Context) error {
	s.mu.Lock()
	cur := s.last
	if cur == nil {
		cur = &scoring{done: make(chan struct{})}
		s.last = cur
		go func() {
			cur.err = s.score()
			s.mu.Lock()
			s.last = nil
			s.mu.Unlock()
			close(cur.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-cur.done:
		return cur.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// wait returns when nothing uses the database any more.
func (s *localScores) wait() {
	s.mu.Lock()
	cur := s.last
	s.mu.Unlock()
	if cur != nil {
		<-cur.done
	}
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
