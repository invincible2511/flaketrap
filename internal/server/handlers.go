package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/quarantine"
	"github.com/invincible2511/flaketrap/internal/repro"
	"github.com/invincible2511/flaketrap/internal/store"
)

const maxMetaBytes = 64 << 10

// maxDuration is more than any CI service lets a job run.
const maxDuration = 35 * 24 * time.Hour

// maxParallelUploads and uploadWait bound the memory that parsing uploads
// uses together. Clients retry a 503.
const (
	maxParallelUploads = 2
	uploadWait         = time.Minute
)

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	// Read the body before taking a slot, or a stalled client would hold it.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes))
	if err != nil {
		s.metrics.uploadsFailed.Add(1)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d bytes", s.cfg.MaxUploadBytes))
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("read upload: %v", err))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	case <-time.After(uploadWait):
		writeBusy(w)
		return
	case <-r.Context().Done():
		return
	}
	p := principalFrom(r.Context())
	res, code, err := s.ingestUpload(r, p)
	if err != nil {
		s.metrics.uploadsFailed.Add(1)
		if code == http.StatusInternalServerError {
			s.internalError(w, err)
			return
		}
		writeError(w, code, err.Error())
		return
	}
	if res.Duplicate {
		s.metrics.uploadsDuplicate.Add(1)
	} else {
		s.metrics.uploadsOK.Add(1)
	}
	if res.InfraExcluded {
		s.log.Warn("upload marked as infrastructure failure", "run", res.RunID)
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) ingestUpload(r *http.Request, p principal) (api.UploadResponse, int, error) {
	var out api.UploadResponse
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		return out, http.StatusUnsupportedMediaType, errors.New("want multipart/form-data")
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return out, http.StatusBadRequest, fmt.Errorf("read multipart: %w", err)
	}

	var (
		meta      api.UploadMeta
		haveMeta  bool
		owners    map[string]string
		results   []junit.Result
		reruns    [api.MaxReruns + 1][]junit.Result
		first     int
		sums      []string
		firstErr  error
		budget    = s.cfg.MaxDecompressedBytes
		casesLeft = junit.DefaultLimits.MaxCases
	)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, http.StatusBadRequest, fmt.Errorf("read multipart: %w", err)
		}
		field, rerun := part.FormName(), 0
		if n, ok := strings.CutPrefix(field, api.FieldRerun); ok {
			if rerun, err = strconv.Atoi(n); err != nil || rerun < 1 || rerun > api.MaxReruns {
				return out, http.StatusBadRequest, fmt.Errorf("field %q: want %s1 to %s%d", field, api.FieldRerun, api.FieldRerun, api.MaxReruns)
			}
			field = api.FieldReport
		}
		switch field {
		case api.FieldMeta:
			body, err := io.ReadAll(io.LimitReader(part, maxMetaBytes+1))
			if err != nil || len(body) > maxMetaBytes {
				return out, http.StatusBadRequest, errors.New("meta field missing or larger than 64 KB")
			}
			if err := json.Unmarshal(body, &meta); err != nil {
				return out, http.StatusBadRequest, fmt.Errorf("meta: %w", err)
			}
			haveMeta = true
		case api.FieldOwners:
			if owners != nil {
				return out, http.StatusBadRequest, errors.New("more than one owners field")
			}
			raw, err := io.ReadAll(io.LimitReader(part, api.MaxOwnersBytes+1))
			if err != nil {
				return out, http.StatusBadRequest, fmt.Errorf("read owners: %w", err)
			}
			cr, err := decompressed(raw)
			if err != nil {
				return out, http.StatusBadRequest, fmt.Errorf("owners: %w", err)
			}
			body, err := io.ReadAll(io.LimitReader(cr, api.MaxOwnersBytes+1))
			if err != nil || len(body) > api.MaxOwnersBytes {
				return out, http.StatusBadRequest, errors.New("owners field broken or larger than 8 MB")
			}
			if err := json.Unmarshal(body, &owners); err != nil {
				return out, http.StatusBadRequest, fmt.Errorf("owners: %w", err)
			}
		case api.FieldReport:
			raw, err := io.ReadAll(part)
			if err != nil {
				return out, http.StatusBadRequest, fmt.Errorf("read report: %w", err)
			}
			sum := sha256.Sum256(raw)
			sums = append(sums, hex.EncodeToString(sum[:]))
			out.Files++
			if rerun == 0 {
				first++
			}
			// The limits cover the whole upload. A zero limit would mean
			// "default" to the parser, so an exhausted budget stops here.
			if budget <= 0 || casesLeft <= 0 {
				return out, http.StatusRequestEntityTooLarge, errors.New("upload exceeds the decompressed size or test case limit")
			}
			opt := s.cfg.Parse
			opt.Limits.MaxBytes = budget
			opt.Limits.MaxCases = casesLeft
			cr, err := decompressed(raw)
			var rs []junit.Result
			if err == nil {
				rs, err = junit.Parse(cr, opt)
			}
			if cr != nil {
				// Charged even when parsing failed, or broken reports
				// would cost nothing.
				budget -= cr.n
			}
			if errors.Is(err, junit.ErrTooLarge) || errors.Is(err, junit.ErrTooMany) {
				return out, http.StatusRequestEntityTooLarge, errors.New("upload exceeds the decompressed size or test case limit")
			}
			if err != nil {
				s.log.Warn("skipping unreadable report", "file", part.FileName(), "err", err)
				out.Skipped++
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			casesLeft -= len(rs)
			if rerun > 0 {
				reruns[rerun] = append(reruns[rerun], rs...)
			} else {
				results = append(results, rs...)
			}
		default:
			_, _ = io.Copy(io.Discard, part)
		}
	}
	if !haveMeta {
		return out, http.StatusBadRequest, errors.New("missing meta field")
	}
	if meta.Suite == "" {
		return out, http.StatusBadRequest, errors.New("meta: suite is required")
	}
	if err := store.CheckNames(store.Run{
		Repo: meta.Repo, Suite: meta.Suite, SHA: meta.SHA, Tree: meta.Tree, Variant: meta.Variant,
		Branch: meta.Branch, CIRunID: meta.RunID, CIJob: meta.Job,
	}); err != nil {
		return out, http.StatusBadRequest, fmt.Errorf("meta: %w", err)
	}
	if meta.Tree != "" && !api.ValidTree(meta.Tree) {
		return out, http.StatusBadRequest, errors.New("meta: tree must be the full git tree ID")
	}
	if first == 0 {
		return out, http.StatusBadRequest, errors.New("no report files")
	}
	if out.Skipped == out.Files {
		return out, http.StatusBadRequest, fmt.Errorf("no report could be parsed: %v", firstErr)
	}
	if p.token.Scope == store.ScopeIngest {
		if meta.Repo == "" {
			meta.Repo = p.token.Repo
		}
		if meta.Repo != p.token.Repo {
			return out, http.StatusForbidden, fmt.Errorf("this token may only upload to %s", p.token.Repo)
		}
	}
	results = junit.Combine(results)
	for _, again := range reruns {
		results = junit.Rerun(results, junit.Combine(again))
	}
	// A client clock that is off, or a forged time, must not escape
	// retention or reorder history, and scoring skips runs in the future.
	now := s.cfg.Now()
	if meta.StartedAt.IsZero() || meta.StartedAt.After(now) {
		meta.StartedAt = now
	}
	if meta.StartedAt.Before(now.Add(-s.cfg.Retention)) {
		return out, http.StatusBadRequest, errors.New("meta: started_at is older than the retention period")
	}
	took := time.Duration(meta.DurationMS) * time.Millisecond
	if meta.DurationMS < 0 || meta.DurationMS > maxDuration.Milliseconds() {
		// Not worth losing the results for.
		took = 0
	}
	res, err := s.st.Ingest(r.Context(), store.Run{
		Repo: meta.Repo, Suite: meta.Suite, SHA: meta.SHA, Tree: meta.Tree, Branch: meta.Branch, PR: meta.PR,
		CIRunID: meta.RunID, CIJob: meta.Job, CIAttempt: meta.Attempt, Variant: meta.Variant,
		StartedAt: meta.StartedAt.UTC(), CommitTime: meta.CommitTime, Cancelled: meta.Cancelled, Duration: took,
		IdemKey: api.IdemKey(meta, sums), Owners: owners,
	}, results)
	if err != nil {
		return out, http.StatusInternalServerError, err
	}
	out.RunID, out.Duplicate, out.Total, out.Failed, out.InfraExcluded = res.RunID, res.Duplicate, res.Total, res.Failed, res.InfraExcluded
	return out, http.StatusAccepted, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func isGzip(b []byte) bool { return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b }

// decompressed unwraps one gzip layer here rather than in the parser, so
// the bytes charged against the upload's decompression budget are the
// bytes actually parsed. A second gzip layer would escape that count and
// is refused.
func decompressed(raw []byte) (*countingReader, error) {
	if !isGzip(raw) {
		return &countingReader{r: bytes.NewReader(raw)}, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	br := bufio.NewReader(zr)
	if head, _ := br.Peek(2); isGzip(head) {
		return nil, errors.New("nested gzip is not accepted")
	}
	return &countingReader{r: br}, nil
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) runSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad run id")
		return
	}
	// Asked before reading the summary, which would otherwise be out of date
	// if the run was scored in between.
	pending, err := s.st.AnyPending(r.Context(), id)
	if err != nil {
		s.internalError(w, err)
		return
	}
	sum, err := s.st.RunSummary(r.Context(), id, s.cfg.Now())
	if err == nil && !principalFrom(r.Context()).canRead(sum.Run.Repo) {
		// Not 403: do not reveal that another repository's run exists.
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	if pending {
		pending = !s.settle(r.Context(), summaryWait, id)
		if sum, err = s.st.RunSummary(r.Context(), id, s.cfg.Now()); err != nil {
			s.internalError(w, err)
			return
		}
		sum.Pending = pending
	}
	if sum.Tests == nil {
		sum.Tests = []store.RunTest{}
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	runs, err := s.st.Runs(r.Context(), store.RunFilter{Repo: q.Get("repo"), Suite: q.Get("suite"), Limit: min(max(limit, 0), 500)})
	if err != nil {
		s.internalError(w, err)
		return
	}
	if runs == nil {
		runs = []store.RunInfo{}
	}
	writeJSON(w, http.StatusOK, struct {
		Runs []store.RunInfo `json:"runs"`
	}{runs})
}

// setup tells "flaketrap doctor" how the server sees a repository and the
// token.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	now := s.cfg.Now().UTC()
	out := api.Setup{Version: s.cfg.Version, Time: now, Scope: p.token.Scope, TokenRepo: p.token.Repo, Suites: []store.SuiteHealth{}}
	repo := r.URL.Query().Get("repo")
	// Without access to repo the answer still tells which one the token is for.
	if repo != "" && p.canRead(repo) {
		suites, err := s.st.Health(r.Context(), repo, now.Add(-s.cfg.Score.Window), s.cfg.Protected)
		if err != nil {
			s.internalError(w, err)
			return
		}
		out.Suites = append(out.Suites, suites...)
	}
	writeJSON(w, http.StatusOK, out)
}

// listCIRuns tells an import what the server already has.
func (s *Server) listCIRuns(w http.ResponseWriter, r *http.Request) {
	repo := r.URL.Query().Get("repo")
	if p := principalFrom(r.Context()); !p.canRead(repo) {
		writeError(w, http.StatusForbidden, fmt.Sprintf("this token may only read %s", p.token.Repo))
		return
	}
	runs, err := s.st.CIRuns(r.Context(), repo)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.CIRunList{Runs: runs})
}

// listQuarantine returns JSON by default, the committed file format with
// format=yaml, or a skip export with format=<runner>.
func (s *Server) listQuarantine(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	q := r.URL.Query()
	repo, suite := q.Get("repo"), q.Get("suite")
	if p.token.Scope == store.ScopeIngest {
		if repo == "" {
			repo = p.token.Repo
		}
		if !p.canRead(repo) {
			writeError(w, http.StatusForbidden, fmt.Sprintf("this token may only read %s", p.token.Repo))
			return
		}
	}
	if repo == "" && suite != "" {
		repos, err := s.st.SuiteRepos(r.Context(), suite)
		if err != nil {
			s.internalError(w, err)
			return
		}
		if len(repos) > 1 {
			// Merging would let one repository's quarantine mute another's.
			writeError(w, http.StatusBadRequest, fmt.Sprintf("suite %q exists in %d repositories; pass repo", suite, len(repos)))
			return
		}
	}
	// The run wrapper asks right after uploading; decide on states that
	// include that upload. When scoring takes too long, the last states beat
	// a client timeout, which would fail the build.
	pending, err := s.st.PendingRuns(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	if !s.settle(r.Context(), quarantineWait, pending...) {
		s.log.Warn("quarantine list served with the states of the last pass; scoring is still running")
	}
	entries, err := s.st.QuarantineList(r.Context(), store.QuarantineFilter{Repo: repo, Suite: suite}, s.cfg.Now())
	if err != nil {
		s.internalError(w, err)
		return
	}
	switch format := q.Get("format"); format {
	case "", "json":
		if entries == nil {
			entries = []store.QuarantineEntry{}
		}
		writeJSON(w, http.StatusOK, api.QuarantineList{Tests: entries})
	case "yaml":
		if suite == "" {
			writeError(w, http.StatusBadRequest, "format=yaml needs suite")
			return
		}
		w.Header().Set("Content-Type", "application/yaml")
		if err := quarantine.Write(w, quarantine.FromEntries(suite, entries)); err != nil {
			s.log.Error("write quarantine file", "err", err)
		}
	default:
		var buf bytes.Buffer
		if err := quarantine.Export(&buf, format, entries); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	}
}

func (s *Server) addQuarantine(w http.ResponseWriter, r *http.Request) {
	var req api.QuarantineRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMetaBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("bad request body: %v", err))
		return
	}
	if req.Suite == "" || req.Key == "" {
		writeError(w, http.StatusBadRequest, "suite and key are required")
		return
	}
	now := s.cfg.Now()
	if !req.ExpiresAt.IsZero() && !req.ExpiresAt.After(now) {
		writeError(w, http.StatusBadRequest, "expires_at is in the past")
		return
	}
	err := s.st.Quarantine(r.Context(), store.QuarantineRequest{
		TestRef: store.TestRef{Repo: req.Repo, Suite: req.Suite, Key: req.Key},
		Mode:    req.Mode, Source: store.SourceManual, Reason: req.Reason, Owner: req.Owner,
		ExpiresAt: req.ExpiresAt, Actor: principalFrom(r.Context()).actor(),
	}, now)
	if s.storeError(w, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeQuarantine(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ref := store.TestRef{Repo: q.Get("repo"), Suite: q.Get("suite"), Key: q.Get("key")}
	if ref.Suite == "" || ref.Key == "" {
		writeError(w, http.StatusBadRequest, "suite and key are required")
		return
	}
	err := s.st.Unquarantine(r.Context(), ref, principalFrom(r.Context()).actor(), s.cfg.Now())
	if s.storeError(w, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeError writes a response for err and reports whether it did. Store
// validation messages name only what the caller sent, so they are safe to
// return.
func (s *Server) storeError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case strings.Contains(err.Error(), "unknown quarantine mode"), strings.Contains(err.Error(), "more than one repository"):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.internalError(w, err)
	}
	return true
}

func (s *Server) testDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad test id")
		return
	}
	d, err := s.st.Test(r.Context(), id, 200, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "test not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.TestDetail{TestDetail: d, Reproduce: repro.For(d)})
}
