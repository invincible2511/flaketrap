package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

func TestSharedErrorsPage(t *testing.T) {
	e, ctx := newEnv(t, nil), context.Background()
	b := e.browser()
	b.login(e.read)
	if _, body := b.get("/errors"); !strings.Contains(body, "No two tests share an error") {
		t.Fatal("the page without errors does not say so")
	}
	for i := range 12 {
		var rs []junit.Result
		for _, name := range []string{"TestA", "TestB"} {
			rs = append(rs, junit.Result{Key: "p::" + name, Classname: "p", Name: name, Outcome: junit.Passed, Attempts: 2, FailedAttempts: 1, Message: "<b>timed out waiting for lock " + fmt.Sprint(i)})
		}
		for j := range 8 {
			name := fmt.Sprint("TestOK", j)
			rs = append(rs, junit.Result{Key: "p::" + name, Classname: "p", Name: name, Outcome: junit.Passed, Attempts: 1})
		}
		sha := fmt.Sprint("s", i)
		if _, err := e.st.Ingest(ctx, store.Run{Repo: "acme/api", Suite: "api", SHA: sha, StartedAt: now.Add(time.Duration(i-12) * time.Hour), IdemKey: sha}, rs); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.fullRescore(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	_, body := e.do("GET", "/api/v1/errors", e.read, nil, "")
	var list api.ErrorList
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Errors) != 1 || list.Errors[0].Tests != 2 {
		t.Fatalf("errors = %s, %v; want one of two tests", body, err)
	}
	id := list.Errors[0].ID
	_, body = e.do("GET", "/api/v1/tests?error="+id, e.read, nil, "")
	var tests api.TestList
	if err := json.Unmarshal([]byte(body), &tests); err != nil || tests.Total != 2 {
		t.Errorf("tests with the error = %s, %v", body, err)
	}
	for path, want := range map[string]int{"/api/v1/errors?limit=0": http.StatusBadRequest, "/api/v1/tests?error=x": http.StatusBadRequest, "/api/v1/errors?repo=other/repo": http.StatusOK} {
		if resp, body := e.do("GET", path, e.read, nil, ""); resp.StatusCode != want {
			t.Errorf("%s = %d %s, want %d", path, resp.StatusCode, body, want)
		}
	}
	if resp, _ := e.do("GET", "/api/v1/errors", e.ingest, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an ingest token reads errors: %d", resp.StatusCode)
	}

	for path, want := range map[string][]string{
		"/errors":                       {"2 tests</a>: &lt;b&gt;timed out waiting for lock 11", `href="/?error=` + id + `"`},
		"/?error=" + id:                 {"Tests with the same error", "<summary>&lt;b&gt;timed out", `name="error" value="` + id + `"`, "1 to 2 of 2"},
		"/?error=" + "0000000000000000": {"No tests match"},
		fmt.Sprintf("/tests/%d", list.Errors[0].Examples[0].TestID): {`<a href="/?error=` + id + `">1 other test</a>`},
	} {
		_, body := b.get(path)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s does not contain %q", path, w)
			}
		}
	}
}
