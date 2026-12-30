package server

import (
	"net/http"
	"net/url"

	"github.com/invincible2511/flaketrap/internal/mcp"
	"github.com/invincible2511/flaketrap/internal/store"
)

// mcpHandler serves AI assistants. They use the same tokens as the API.
func (s *Server) mcpHandler() http.Handler {
	h := &mcp.Server{Store: s.st, Version: s.cfg.Version, BaseURL: s.cfg.PublicURL, Now: s.cfg.Now, StartSearch: s.searchTurn, Protected: s.cfg.Protected,
		Failed: func(err error) { s.log.Error("MCP request failed", "err", err) }}
	auth := s.authAPI(h.ServeHTTP, store.ScopeRead, store.ScopeAdmin)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only browsers send it. Comparing it with the Host header would not
		// help against DNS rebinding, where both name the attacker's site.
		if o := r.Header.Get("Origin"); o != "" && o != origin(s.cfg.PublicURL) {
			writeError(w, http.StatusForbidden, "requests from web pages are refused")
			return
		}
		auth.ServeHTTP(w, r)
	})
}

func origin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
