package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const (
	flakyError = "store_test.go:41: timed out waiting for lock"
	prSHA      = "abcdef0123456789abcdef0123456789abcdef01"
)

// newStore returns a store and functions that add a run and score all runs.
func newStore(t *testing.T) (st *store.Store, ingest func(run store.Run, failed map[string]string), rescore func()) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ingest = func(run store.Run, failed map[string]string) {
		t.Helper()
		var rs []junit.Result
		for i := range 12 {
			name := fmt.Sprintf("Test%c", 'A'+i)
			r := junit.Result{Key: "example.com/a::" + name, Classname: "example.com/a", Name: name, Outcome: junit.Passed, Attempts: 1, Runner: "go"}
			if msg, ok := failed[name]; ok {
				r.Outcome, r.FailedAttempts, r.Message, r.FailureFP = junit.Failed, 1, msg, junit.Fingerprint(msg)
			}
			rs = append(rs, r)
		}
		run.Repo, run.Suite = "acme/api", "unit"
		run.IdemKey = fmt.Sprint(run.SHA, run.CIJob, run.StartedAt)
		if _, err := st.Ingest(ctx, run, rs); err != nil {
			t.Fatal(err)
		}
	}
	rescore = func() {
		t.Helper()
		if _, err := st.Rescore(ctx, now, score.DefaultConfig(), store.ProtectedBranches([]string{"main"})); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateCosts(ctx, now, score.DefaultConfig().Window, nil); err != nil {
			t.Fatal(err)
		}
	}
	return st, ingest, rescore
}

func newServer(t *testing.T) *Server {
	t.Helper()
	st, ingest, rescore := newStore(t)
	for i := range 20 {
		run := store.Run{SHA: fmt.Sprintf("%040x", i+1), Branch: "main", StartedAt: now.Add(time.Duration(i-40) * time.Hour)}
		failed := map[string]string{"TestB": "always wrong"}
		if i%4 == 0 {
			failed["TestA"] = flakyError
		}
		ingest(run, failed)
		// The same commit passes when it runs again.
		run.StartedAt = run.StartedAt.Add(10 * time.Minute)
		ingest(run, map[string]string{"TestB": "always wrong"})
	}
	ingest(store.Run{SHA: strings.Repeat("e", 40), Branch: "fix", PR: 7, StartedAt: now.Add(-3 * time.Hour)}, map[string]string{"TestD": "old push"})
	ingest(store.Run{SHA: prSHA, Branch: "fix", PR: 7, StartedAt: now.Add(-2 * time.Hour), CIJob: "one"},
		map[string]string{"TestA": flakyError, "TestB": "always wrong", "TestC": "expected 1, got 2"})
	ingest(store.Run{SHA: prSHA, Branch: "fix", PR: 7, StartedAt: now.Add(-1 * time.Hour), CIJob: "two"},
		map[string]string{"TestA": "store.go:9: nil pointer dereference", "TestB": "always wrong", "TestC": "expected 1, got 2"})
	// This one passed on the same commit in the other job.
	ingest(store.Run{SHA: strings.Repeat("d", 40), Branch: "other", StartedAt: now.Add(-2 * time.Hour), CIJob: "one"}, map[string]string{"TestE": "lost connection"})
	ingest(store.Run{SHA: strings.Repeat("d", 40), Branch: "other", StartedAt: now.Add(-1 * time.Hour), CIJob: "two"}, nil)
	rescore()
	return &Server{Store: st, Version: "1.2.3", BaseURL: "https://flaky.example.com/", Now: func() time.Time { return now },
		Failed: func(err error) { t.Error(err) }}
}

// ask calls a tool the old way and returns its text.
func ask(t *testing.T, s *Server, name, args string) (text string, isError bool) {
	t.Helper()
	answer := s.Local(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
	var r struct {
		Result struct {
			Content []struct{ Type, Text string }
			IsError bool
		}
		Error *rpcError
	}
	if err := json.Unmarshal(answer, &r); err != nil || r.Error != nil || len(r.Result.Content) != 1 {
		t.Fatalf("%s %s = %s, %v", name, args, answer, err)
	}
	return r.Result.Content[0].Text, r.Result.IsError
}

func into(t *testing.T, s *Server, name, args string, v any) {
	t.Helper()
	text, isError := ask(t, s, name, args)
	if isError {
		t.Fatalf("%s %s: %s", name, args, text)
	}
	if err := json.Unmarshal([]byte(text), v); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, st *store.Store, args string) (checkResult, string) {
	t.Helper()
	var got checkResult
	into(t, &Server{Store: st, Now: func() time.Time { return now }, Failed: func(err error) { t.Error(err) }}, "check_failures", args, &got)
	verdicts := ""
	for _, f := range got.Failures {
		verdicts += f.Key[len("example.com/a::"):] + "=" + string(f.Verdict) + " "
	}
	return got, strings.TrimSpace(verdicts)
}

func TestCheckFailuresOfABrokenTest(t *testing.T) {
	st, ingest, rescore := newStore(t)
	for i := range 13 {
		run := store.Run{SHA: fmt.Sprintf("%040x", i+1), Branch: "main", StartedAt: now.Add(time.Duration(i-40) * time.Hour)}
		if i >= 10 {
			ingest(run, map[string]string{"TestA": "cannot load the cart"})
		} else {
			ingest(run, nil)
		}
	}
	ingest(store.Run{SHA: strings.Repeat("a", 40), Branch: "x", PR: 7, StartedAt: now.Add(-3 * time.Hour)}, map[string]string{"TestA": "cannot load the cart"})
	ingest(store.Run{SHA: strings.Repeat("b", 40), Branch: "y", PR: 8, StartedAt: now.Add(-2 * time.Hour)}, map[string]string{"TestA": "cannot save the user"})
	rescore()
	for args, want := range map[string]Verdict{
		fmt.Sprintf(`{"sha":"%040x"}`, 11): Unknown, // the change that broke it
		fmt.Sprintf(`{"sha":"%040x"}`, 13): Broken,
		`{"pr":7}`:                         Broken,
		`{"pr":8}`:                         BrokenNewError,
	} {
		if _, got := check(t, st, args); got != "TestA="+string(want) {
			t.Errorf("%s: %s, want %s", args, got, want)
		}
	}
}

// Quarantine accepts the errors on record, also those of real bugs.
func TestCheckFailuresWithAnAcceptedError(t *testing.T) {
	ctx := context.Background()
	st, ingest, rescore := newStore(t)
	for i := range 10 {
		ingest(store.Run{SHA: fmt.Sprintf("%040x", i+1), Branch: "main", StartedAt: now.Add(time.Duration(i-40) * time.Hour)}, nil)
	}
	wrong := map[string]string{"TestC": "order total is computed wrongly"}
	ingest(store.Run{SHA: strings.Repeat("a", 40), Branch: "x", PR: 11, StartedAt: now.Add(-3 * time.Hour)}, wrong)
	rescore()
	ref := store.TestRef{Repo: "acme/api", Suite: "unit", Key: "example.com/a::TestC"}
	if err := st.Quarantine(ctx, store.QuarantineRequest{TestRef: ref, Actor: "me"}, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ingest(store.Run{SHA: strings.Repeat("b", 40), Branch: "y", PR: 12, StartedAt: now.Add(-time.Hour)}, wrong)
	rescore()
	if _, got := check(t, st, `{"pr":12}`); got != "TestC="+string(Accepted) {
		t.Errorf("in quarantine: %s", got)
	}
	if err := st.Unquarantine(ctx, ref, "me", now); err != nil {
		t.Fatal(err)
	}
	if _, got := check(t, st, `{"pr":12}`); got != "TestC="+string(Unknown) {
		t.Errorf("after quarantine: %s", got)
	}
}

func TestCheckFailuresPicksTheRightCommit(t *testing.T) {
	st, ingest, rescore := newStore(t)
	sha := func(c string) string { return strings.Repeat(c, 40) }
	ingest(store.Run{SHA: sha("a"), Branch: "main", StartedAt: now.Add(-5 * time.Hour)}, nil)
	// A fork can call its branch main too.
	ingest(store.Run{SHA: sha("b"), Branch: "main", PR: 9, StartedAt: now.Add(-1 * time.Hour)}, map[string]string{"TestA": "boom"})
	// Somebody ran the job of the first commit again.
	ingest(store.Run{SHA: sha("d"), Branch: "x", PR: 7, StartedAt: now.Add(-3 * time.Hour), CommitTime: now.Add(-3 * time.Hour)}, map[string]string{"TestB": "boom"})
	ingest(store.Run{SHA: sha("c"), Branch: "x", PR: 7, StartedAt: now.Add(-2 * time.Hour), CommitTime: now.Add(-4 * time.Hour)}, nil)
	ingest(store.Run{SHA: sha("e"), Branch: "x", PR: 5, StartedAt: now.Add(-9 * time.Hour), CommitTime: now.Add(-9 * time.Hour)}, nil)
	rescore()
	for args, want := range map[string]string{`{"branch":"main"}`: sha("a"), `{"pr":9}`: sha("b"), `{"pr":7}`: sha("d"), `{"branch":"x"}`: sha("d")} {
		if got, _ := check(t, st, args); got.Commit != want {
			t.Errorf("%s looked at %s, want %s", args, got.Commit, want)
		}
	}
	if got, _ := check(t, st, `{"branch":"x"}`); got.PR != 7 || !strings.Contains(got.Note, "such as 5") {
		t.Errorf("a branch of two pull requests = %+v", got)
	}
}

func TestCheckFailures(t *testing.T) {
	s := newServer(t)
	for _, args := range []string{`{"pr":7}`, `{"sha":"ABCDEF01"}`, `{"branch":"fix","repo":"acme/api"}`} {
		var got checkResult
		into(t, s, "check_failures", args, &got)
		verdicts := map[string]Verdict{}
		for _, f := range got.Failures {
			verdicts[f.Key[len("example.com/a::"):]] = f.Verdict
		}
		// TestA failed twice, once with an error that nobody has seen.
		want := map[string]Verdict{"TestA": NewError, "TestB": Broken, "TestC": Unknown}
		if fmt.Sprint(verdicts) != fmt.Sprint(want) {
			t.Errorf("%s: verdicts = %v, want %v", args, verdicts, want)
		}
		if got.Commit != prSHA || got.Runs != 2 || got.Failures[0].Verdict != Unknown {
			t.Errorf("%s: %+v", args, got)
		}
	}
	var other checkResult
	into(t, s, "check_failures", `{"branch":"other"}`, &other)
	if len(other.Failures) != 1 || other.Failures[0].Verdict != SeenBefore {
		t.Errorf("a failure that passed on the same commit = %+v", other.Failures)
	}
	runs, err := s.Store.Runs(context.Background(), store.RunFilter{PR: 7})
	if err != nil || len(runs) != 3 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	var got checkResult
	into(t, s, "check_failures", fmt.Sprintf(`{"run_id":%d}`, runs[1].ID), &got)
	if got.Counts[KnownFlaky] != 1 || got.Counts[Broken] != 1 || got.Counts[Unknown] != 1 {
		t.Errorf("counts of the first job = %v", got.Counts)
	}
}

func TestListAndGet(t *testing.T) {
	s := newServer(t)
	var list testList
	into(t, s, "list_flaky_tests", `{}`, &list)
	if len(list.Tests) != 2 {
		t.Fatalf("tests = %+v, want the flaky and the broken one", list.Tests)
	}
	into(t, s, "list_flaky_tests", `{"limit":1}`, &list)
	if len(list.Tests) != 1 || list.NextOffset != 1 {
		t.Errorf("first page = %+v", list)
	}
	list = testList{}
	into(t, s, "list_flaky_tests", `{"search":"testl"}`, &list)
	if len(list.Tests) != 1 || list.Tests[0].State != score.Healthy {
		t.Errorf("a search without states = %+v, want the healthy test", list.Tests)
	}
	list = testList{}
	into(t, s, "list_flaky_tests", `{"states":["FLAKY"]}`, &list)
	if len(list.Tests) != 1 {
		t.Fatalf("flaky = %+v", list.Tests)
	}
	var d testDetail
	into(t, s, "get_test", fmt.Sprintf(`{"test_id":%d}`, list.Tests[0].TestID), &d)
	if d.Reproduce == nil || !strings.Contains(d.Reproduce.Commands[0].Command, "go test -failfast") || len(d.Results) != maxHistory {
		t.Errorf("detail = %+v", d)
	}
	if want := fmt.Sprintf("https://flaky.example.com/tests/%d", d.TestID); d.URL != want {
		t.Errorf("url = %q, want %q", d.URL, want)
	}
	if len(d.Errors) != 2 {
		t.Errorf("errors = %+v, want the two different ones", d.Errors)
	}
}

func TestMistakesAreExplained(t *testing.T) {
	s := newServer(t)
	for _, c := range []struct{ tool, args, want string }{
		{"check_failures", `{}`, "exactly one"},
		{"check_failures", `{"pr":7,"branch":"fix"}`, "exactly one"},
		{"check_failures", `{"pr":99}`, "no results"},
		{"check_failures", `{"sha":"a%"}`, "hexadecimal"},
		{"check_failures", `{"run_id":9999}`, "no run"},
		{"list_flaky_tests", `{"state":"FLAKY"}`, `unknown field "state"`},
		{"list_flaky_tests", `{"states":["RED"]}`, "states can be"},
		{"list_flaky_tests", `{"limit":101}`, "between 1 and 100"},
		{"list_flaky_tests", `{"offset":-1}`, "offset"},
		{"list_flaky_tests", `{"error_id":"x"}`, "error_id"},
		{"list_flaky_tests", `{"sort":"x"}`, "sort"},
		{"list_flaky_tests", `[]`, "wrong arguments"},
		{"get_test", `{}`, "test_id is missing"},
		{"get_test", `{"test_id":9999}`, "no test 9999"},
	} {
		if text, isError := ask(t, s, c.tool, c.args); !isError || !strings.Contains(text, c.want) {
			t.Errorf("%s %s = %q, %v; want an error with %q", c.tool, c.args, text, isError, c.want)
		}
	}
}

func TestSchemasMatchArguments(t *testing.T) {
	for _, tool := range toolList {
		var schema struct{ Properties map[string]any }
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		if !tool.Annotations["readOnlyHint"] || tool.Description == "" {
			t.Errorf("%s: %+v", tool.Name, tool)
		}
		s := &Server{}
		for name := range schema.Properties {
			// A list fits no property but states, so a known name is
			// reported by its type.
			_, err := tool.call(s, context.Background(), json.RawMessage(`{"`+name+`":{}}`))
			if err == nil || strings.Contains(err.Error(), "unknown field") {
				t.Errorf("%s does not read %s: %v", tool.Name, name, err)
			}
		}
	}
}

const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

func post(t *testing.T, url, body string, header map[string]string) (int, response) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var r response
	if len(b) > 0 {
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
	}
	return resp.StatusCode, r
}

func TestHTTP(t *testing.T) {
	ts := httptest.NewServer(newServer(t))
	defer ts.Close()
	modern := func(method, name string) map[string]string {
		h := map[string]string{"MCP-Protocol-Version": stateless, "Mcp-Method": method}
		if name != "" {
			h["Mcp-Name"] = name
		}
		return h
	}
	msg := func(method, rest string) string {
		return `{"jsonrpc":"2.0","id":"a","method":"` + method + `","params":{` + meta + rest + `}}`
	}
	for _, c := range []struct {
		what, body   string
		header       map[string]string
		status, code int
	}{
		{"discover", msg("server/discover", ""), modern("server/discover", ""), 200, 0},
		{"list", msg("tools/list", ""), modern("tools/list", ""), 200, 0},
		{"call", msg("tools/call", `,"name":"list_shared_errors"`), modern("tools/call", "list_shared_errors"), 200, 0},
		{"encoded name", msg("tools/call", `,"name":"list_shared_errors"`), modern("tools/call", "=?base64?bGlzdF9zaGFyZWRfZXJyb3Jz?="), 200, 0},
		{"other name in the header", msg("tools/call", `,"name":"get_test"`), modern("tools/call", "list_shared_errors"), 400, codeHeader},
		{"no headers", msg("tools/list", ""), nil, 400, codeHeader},
		{"ping, which this version does not have", msg("ping", ""), modern("ping", ""), 404, codeMethod},
		{"an old version in the message only", strings.Replace(msg("tools/list", ""), stateless, "2025-11-25", 1), modern("tools/list", ""), 400, codeHeader},
		{"unknown method", msg("prompts/list", ""), modern("prompts/list", ""), 404, codeMethod},
		{"unknown tool", msg("tools/call", `,"name":"x"`), modern("tools/call", "x"), 400, codeParams},
		{"unknown version", strings.Replace(msg("tools/list", ""), stateless, "1900-01-01", 1), nil, 400, codeVersion},
		{"no capabilities", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, modern("tools/list", ""), 400, codeParams},
		{"version only in the header", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, modern("tools/list", ""), 400, codeParams},
		{"old handshake", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil, 200, 0},
		{"old list", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, map[string]string{"MCP-Protocol-Version": "2025-06-18"}, 200, 0},
		{"old unknown method", `{"jsonrpc":"2.0","id":1,"method":"x"}`, nil, 200, codeMethod},
		{"notification", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil, 202, 0},
		{"not JSON", `{`, nil, 400, codeParse},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil, 400, codeInvalidRequest},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, nil, 400, codeInvalidRequest},
	} {
		status, r := post(t, ts.URL, c.body, c.header)
		code := 0
		if r.Error != nil {
			code = r.Error.Code
		}
		if status != c.status || code != c.code {
			t.Errorf("%s: status %d, code %d; want %d, %d", c.what, status, code, c.status, c.code)
		}
		if isNew := c.header["Mcp-Method"] != ""; r.Result != nil && (r.Result["resultType"] == "complete") != isNew {
			t.Errorf("%s: resultType = %v", c.what, r.Result["resultType"])
		}
	}
	if _, r := post(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`, nil); r.Result["protocolVersion"] != "2025-11-25" {
		t.Errorf("handshake with an unknown version = %v", r.Result)
	}
	if status, _ := post(t, ts.URL, `{"jsonrpc":"2.0","method":"x","params":"`+strings.Repeat("x", maxMessage)+`"}`, nil); status != http.StatusRequestEntityTooLarge {
		t.Error("a huge message was accepted")
	}
}

func TestLines(t *testing.T) {
	s := newServer(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid or revoked token"}`)
			return
		}
		s.ServeHTTP(w, r)
	}))
	defer ts.Close()
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}

{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{` + meta + `,"name":"list_flaky_tests","arguments":{}}}
{"jsonrpc":"2.0","id":3,"method":"x","params":"` + strings.Repeat("x", maxMessage) + `"}
{"jsonrpc":"2.0","id":4,"method":"ping"}`
	var answers [2]string
	for i, h := range []Handler{s.Local, Proxy(ts.Client(), ts.URL, "secret", "test")} {
		var out bytes.Buffer
		if err := ServeLines(context.Background(), strings.NewReader(in), &out, h); err != nil {
			t.Fatal(err)
		}
		answers[i] = out.String()
		if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 4 || !strings.HasSuffix(lines[3], `"id":4,"result":{}}`) || !strings.Contains(lines[1], "always wrong") || !strings.Contains(lines[2], "too large") {
			t.Errorf("answers = %s", out.String())
		}
	}
	if answers[0] != answers[1] {
		t.Errorf("a server answers differently:\n%s\n%s", answers[0], answers[1])
	}
	if got := string(Proxy(ts.Client(), ts.URL, "wrong", "test")(context.Background(), []byte(`{"jsonrpc":"2.0","id":5,"method":"ping"}`))); !strings.Contains(got, "refused: invalid or revoked token") || !strings.Contains(got, `"id":5`) {
		t.Errorf("answer with a wrong token = %s", got)
	}
}

func TestShorten(t *testing.T) {
	long := strings.Repeat("ü", 1000) + "the end"
	if got := shorten(long, 300); len(got) > 350 || !strings.HasSuffix(got, "the end") || strings.ContainsRune(got, '\ufffd') {
		t.Errorf("shorten = %q", got)
	}
}
