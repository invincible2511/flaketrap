package server

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

func TestReproduceCommand(t *testing.T) {
	e, ctx := newEnv(t, nil), context.Background()
	b := e.browser()
	b.login(e.read)
	sha := strings.Repeat("ab", 20)
	for i := range 10 {
		r := junit.Result{Key: "p.com/a::TestA", Classname: "p.com/a", Name: "TestA", Outcome: junit.Passed, Attempts: 1, Runner: "go"}
		if i == 9 {
			r.Outcome, r.FailedAttempts, r.Message = junit.Failed, 1, "boom"
		}
		old := r
		old.Key, old.Name, old.Runner = "p.com/a::TestOld", "TestOld", ""
		if _, err := e.st.Ingest(ctx, store.Run{Repo: "acme/api", Suite: fmt.Sprint("s", len(old.Runner)), SHA: sha, StartedAt: now.Add(time.Duration(i-12) * time.Hour), IdemKey: fmt.Sprint("a", i)}, []junit.Result{r}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Ingest(ctx, store.Run{Repo: "acme/api", Suite: "old", SHA: sha, StartedAt: now.Add(time.Duration(i-12) * time.Hour), IdemKey: fmt.Sprint("b", i)}, []junit.Result{old}); err != nil {
			t.Fatal(err)
		}
	}
	const want = `go test -failfast -count=29 -run '^TestA$' p.com/a`
	found := 0
	for id := 1; id <= 2; id++ {
		_, body := e.do("GET", fmt.Sprintf("/api/v1/tests/%d", id), e.read, nil, "")
		var d api.TestDetail
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatal(err)
		}
		_, page := b.get(fmt.Sprintf("/tests/%d", id))
		page = html.UnescapeString(page)
		if d.Name == "TestOld" {
			if d.Reproduce != nil || strings.Contains(page, "Reproduce it") {
				t.Errorf("a command for an unknown runner: %+v", d.Reproduce)
			}
			continue
		}
		found++
		if d.Reproduce == nil || d.Reproduce.SHA != sha || len(d.Reproduce.Commands) != 1 || d.Reproduce.Commands[0].Command != want {
			t.Errorf("reproduce = %+v", d.Reproduce)
		}
		for _, w := range []string{want, "1 of the last 10 attempts failed.", "git switch --detach " + sha} {
			if !strings.Contains(page, w) {
				t.Errorf("the page does not show %q", w)
			}
		}
	}
	if found != 1 {
		t.Errorf("found %d tests", found)
	}
}
