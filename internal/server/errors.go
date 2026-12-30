package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/store"
)

const maxErrors = 100

type errorsData struct {
	scope
	Errors []store.SharedError
	// More is set when the page does not show all of them.
	More bool
}

// ErrorURL returns the address of the list of tests with this error.
func (d errorsData) ErrorURL(id string) string {
	return leaderboardData{scope: d.scope, Error: id, Sort: string(store.SortBuilds)}.url(stateChoices[0].Value, 1)
}

func (s *Server) errorsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var (
		d   errorsData
		err error
	)
	if d.scope, err = s.scope(r.Context(), q.Get("repo"), q.Get("suite")); err != nil {
		s.internalError(w, err)
		return
	}
	if d.Errors, err = s.st.SharedErrors(r.Context(), d.Repo, d.Suite, maxErrors+1); err != nil {
		s.internalError(w, err)
		return
	}
	if d.More = len(d.Errors) > maxErrors; d.More {
		d.Errors = d.Errors[:maxErrors]
	}
	s.render(w, r, http.StatusOK, "errors", pageData{Title: "Shared errors", Data: d})
}

func (s *Server) listErrors(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := maxErrors
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be 1 or more, not %q", v))
			return
		}
		limit = min(n, 500)
	}
	errs, err := s.st.SharedErrors(r.Context(), q.Get("repo"), q.Get("suite"), limit)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if errs == nil {
		errs = []store.SharedError{}
	}
	writeJSON(w, http.StatusOK, api.ErrorList{Errors: errs})
}

// errorURL links to the tests of all suites that fail with an error.
func errorURL(id string) string { return "/?error=" + url.QueryEscape(id) }
