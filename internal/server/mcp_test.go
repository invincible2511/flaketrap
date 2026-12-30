package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestMCPNeedsAReadToken(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.PublicURL = "https://flaky.example.com/x" })
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, c := range []struct {
		what, method, token, origin string
		want                        int
	}{
		{"read token", "POST", e.read, "", 200},
		{"no token", "POST", "", "", 401},
		{"ingest token", "POST", e.ingest, "", 403},
		{"other web page", "POST", e.read, "http://evil.example", 403},
		{"own web page", "POST", e.read, "https://flaky.example.com", 200},
		{"old event stream", "GET", e.read, "", 405},
		{"end of an old session", "DELETE", e.read, "", 405},
	} {
		req, err := http.NewRequest(c.method, e.ts.URL+"/mcp", strings.NewReader(list))
		if err != nil {
			t.Fatal(err)
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d", c.what, resp.StatusCode, c.want)
		}
	}
}
