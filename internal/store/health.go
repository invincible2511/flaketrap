package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// SuiteHealth says whether the uploads of a suite can show flaky tests.
type SuiteHealth struct {
	Suite string `json:"suite"`
	// Runs are the uploads since the time that was asked for. The next fields
	// count those among them.
	Runs int       `json:"runs"`
	Last time.Time `json:"last"`
	// NoCommit counts uploads that do not say which commit they tested.
	NoCommit int `json:"no_commit"`
	// Protected counts uploads of protected branches.
	Protected int `json:"protected"`
	// Branches are the branches with the most uploads, without pull requests.
	Branches []string `json:"branches,omitempty"`
	// MassFailures counts uploads that are left out of scoring because nearly
	// every test failed.
	MassFailures int `json:"mass_failures"`
	// Tests are the tests seen since then, and Once those of them that were in
	// one upload only although the suite had others afterwards. Many of them
	// mean that names change.
	Tests int `json:"tests"`
	Once  int `json:"once"`
	// OnceNames are some of those tests.
	OnceNames []string `json:"once_names,omitempty"`
}

// healthNames is how many branches and tests Health names.
const healthNames = 3

// Health describes the suites of a repository by their uploads since then.
func (s *Store) Health(ctx context.Context, repo string, since time.Time, protected Protected) ([]SuiteHealth, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT su.id, su.name, ru.branch, CASE WHEN ru.pr = 0 THEN 0 ELSE 1 END, COUNT(*), MAX(ru.started_at),
			SUM(CASE WHEN ru.sha = '' AND ru.tree = '' THEN 1 ELSE 0 END), SUM(CASE WHEN ru.infra_excluded THEN 1 ELSE 0 END)
		FROM runs ru JOIN suites su ON su.id = ru.suite_id JOIN repos re ON re.id = su.repo_id
		WHERE re.name = ? AND ru.started_at >= ?
		GROUP BY su.id, su.name, ru.branch, CASE WHEN ru.pr = 0 THEN 0 ELSE 1 END
		ORDER BY su.name, 5 DESC, ru.branch`, repo, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: health: %w", err)
	}
	defer rows.Close()
	var (
		out []SuiteHealth
		ids []int64
	)
	for rows.Next() {
		var (
			id, last                 int64
			name, branch             string
			pr, runs, noCommit, mass int
		)
		if err := rows.Scan(&id, &name, &branch, &pr, &runs, &last, &noCommit, &mass); err != nil {
			return nil, fmt.Errorf("store: scan health: %w", err)
		}
		if len(ids) == 0 || ids[len(ids)-1] != id {
			ids = append(ids, id)
			out = append(out, SuiteHealth{Suite: name})
		}
		h := &out[len(out)-1]
		h.Runs += runs
		h.NoCommit += noCommit
		h.MassFailures += mass
		if t := time.UnixMilli(last).UTC(); t.After(h.Last) {
			h.Last = t
		}
		if protected(branch, pr) {
			h.Protected += runs
		}
		if pr == 0 && branch != "" && len(h.Branches) < healthNames {
			h.Branches = append(h.Branches, branch)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: health: %w", err)
	}
	for i := range out {
		if err := s.testHealth(ctx, ids[i], since, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) testHealth(ctx context.Context, suite int64, since time.Time, h *SuiteHealth) error {
	// A test is seen by the start of an upload, so two equal times are one
	// upload. Those of the last one may still come back.
	var once sql.NullInt64
	last := h.Last.UnixMilli()
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), SUM(CASE WHEN first_seen = last_seen AND last_seen < ? THEN 1 ELSE 0 END)
		FROM tests WHERE suite_id = ? AND last_seen >= ?`, last, suite, since.UnixMilli()).Scan(&h.Tests, &once); err != nil {
		return fmt.Errorf("store: health of tests: %w", err)
	}
	if h.Once = int(once.Int64); h.Once == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key FROM tests WHERE suite_id = ? AND last_seen >= ? AND first_seen = last_seen AND last_seen < ?
		ORDER BY last_seen DESC, key LIMIT ?`, suite, since.UnixMilli(), last, healthNames)
	if err != nil {
		return fmt.Errorf("store: health of tests: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return fmt.Errorf("store: scan health of tests: %w", err)
		}
		h.OnceNames = append(h.OnceNames, key)
	}
	return rows.Err()
}
