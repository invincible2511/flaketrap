package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runMCP(ctx context.Context, env map[string]string, in io.Reader, args ...string) result {
	var out, errb bytes.Buffer
	a := &app{stdin: in, stdout: &out, stderr: &errb, getenv: func(k string) string { return env[k] },
		now: func() time.Time { return start.Add(10 * 24 * time.Hour) }, log: slog.New(slog.NewTextHandler(&errb, nil))}
	code := a.run(ctx, append([]string{"mcp"}, args...))
	return result{code, out.String(), errb.String()}
}

const mcpCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_flaky_tests"}}` + "\n"

func TestMCPFromTheLocalDatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), "f.db")
	if r := runMCP(context.Background(), nil, strings.NewReader(mcpCall), "-db", db); r.code != 1 || !strings.Contains(r.stderr, "no database") || r.stdout != "" {
		t.Errorf("without a database = %+v", r)
	}
	if r := runCLI(t, nil, "migrate", "-db", db); r.code != 0 {
		t.Fatal(r.stderr)
	}
	r := runMCP(context.Background(), nil, strings.NewReader(mcpCall), "-db", db)
	if r.code != 0 || !strings.Contains(r.stdout, `{\"tests\":[]}`) || strings.Count(r.stdout, "\n") != 1 {
		t.Errorf("mcp = %+v", r)
	}
}

func TestMCPFromAServer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer ts.Close()
	env := map[string]string{"FLAKETRAP_SERVER": ts.URL + "/", "FLAKETRAP_TOKEN": "t"}
	if r := runMCP(context.Background(), env, strings.NewReader(mcpCall)); r.code != 0 || r.stdout != `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n" {
		t.Errorf("mcp = %+v", r)
	}
	env["FLAKETRAP_SERVER"] = ts.URL + "/old"
	if r := runMCP(context.Background(), env, strings.NewReader(mcpCall)); !strings.Contains(r.stdout, "0.0.6 or later") {
		t.Errorf("an old server = %+v", r)
	}
}

// The signal must end the command although it waits for input.
func TestMCPStops(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan result, 1)
	go func() { done <- runMCP(ctx, nil, in, "-server", "http://127.0.0.1:1") }()
	select {
	case r := <-done:
		if r.code != 0 {
			t.Errorf("mcp = %+v", r)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("mcp does not stop")
	}
}

// A client gives up on a slow start, but not on a slow answer.
func TestLocalScoresGoOnWithoutTheCaller(t *testing.T) {
	var runs atomic.Int32
	goOn := make(chan struct{})
	s := &localScores{score: func() error { runs.Add(1); <-goOn; return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.refresh(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a slow start gives %v, want the deadline", err)
	}
	close(goOn)
	s.wait()
	if err := s.refresh(context.Background()); err != nil || runs.Load() > 2 {
		t.Errorf("refresh = %v after %d runs", err, runs.Load())
	}
}
