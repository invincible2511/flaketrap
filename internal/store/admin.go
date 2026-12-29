package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/score"
)

// ErrNotFound is returned when a test, run, token or quarantine entry does
// not exist.
var ErrNotFound = errors.New("store: not found")

// Token scopes. Ingest tokens are bound to one repository and may upload
// and read that repository's quarantine list and run summaries; read tokens
// may read everything; admin tokens may also change quarantine.
const (
	ScopeIngest = "ingest"
	ScopeRead   = "read"
	ScopeAdmin  = "admin"
)

// tokenPrefix marks flaketrap tokens so secret scanners can recognise them.
const tokenPrefix = "ft_"

// Token is a stored API token. The secret itself is never stored.
type Token struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Scope      string    `json:"scope"`
	Repo       string    `json:"repo,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	RevokedAt  time.Time `json:"revoked_at,omitzero"`
}

// CreateToken stores a new token and returns its secret, which is shown
// once. Ingest tokens need a repository.
func (s *Store) CreateToken(ctx context.Context, name, scope, repo string, now time.Time) (string, Token, error) {
	switch scope {
	case ScopeIngest:
		if repo == "" {
			return "", Token{}, errors.New("store: an ingest token needs a repository")
		}
	case ScopeRead, ScopeAdmin:
	default:
		return "", Token{}, fmt.Errorf("store: unknown token scope %q", scope)
	}
	secret, err := newSecret(tokenPrefix)
	if err != nil {
		return "", Token{}, err
	}
	t := Token{Name: name, Scope: scope, Repo: repo, CreatedAt: now.UTC().Truncate(time.Millisecond)}
	err = s.tx(ctx, func(tx *transaction) error {
		var repoID any
		if repo != "" {
			id, err := ensureRepo(ctx, tx, repo)
			if err != nil {
				return err
			}
			repoID = id
		}
		return tx.QueryRowContext(ctx, `INSERT INTO tokens (name, hash, scope, repo_id, created_at)
			VALUES (?, ?, ?, ?, ?) RETURNING id`, name, hashToken(secret), scope, repoID, now.UnixMilli()).Scan(&t.ID)
	})
	if err != nil {
		return "", Token{}, fmt.Errorf("store: create token: %w", err)
	}
	return secret, t, nil
}

func newSecret(prefix string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("store: entropy: %w", err)
	}
	return prefix + hex.EncodeToString(raw), nil
}

func hashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// VerifyToken returns the live token matching secret, or ErrNotFound. The
// lookup is by SHA-256 hash, so timing reveals nothing about the secret.
func (s *Store) VerifyToken(ctx context.Context, secret string, now time.Time) (Token, error) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return Token{}, ErrNotFound
	}
	return s.liveToken(ctx, now, `t.hash = ?`, hashToken(secret))
}

// liveToken returns the token matching where unless it is revoked, and
// records its use.
func (s *Store) liveToken(ctx context.Context, now time.Time, where string, args ...any) (Token, error) {
	var (
		t       Token
		repo    sql.NullString
		created int64
		used    sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT t.id, t.name, t.scope, re.name, t.created_at, t.last_used_at
		FROM tokens t LEFT JOIN repos re ON re.id = t.repo_id
		WHERE t.revoked_at IS NULL AND `+where, args...).
		Scan(&t.ID, &t.Name, &t.Scope, &repo, &created, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("store: verify token: %w", err)
	}
	t.Repo = repo.String
	t.CreatedAt = time.UnixMilli(created).UTC()
	// Record use at most once a minute, and only when nobody is writing: a
	// busy database must not turn a valid token away or slow a read down.
	if !used.Valid || now.UnixMilli()-used.Int64 > time.Minute.Milliseconds() {
		record := func() {
			if _, err := s.db.ExecContext(ctx, `UPDATE tokens SET last_used_at = ? WHERE id = ?`, now.UnixMilli(), t.ID); err == nil {
				used = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
			}
		}
		if s.db.postgres {
			record()
		} else {
			select {
			case s.writer <- struct{}{}:
				record()
				s.unlockWriter()
			default:
			}
		}
	}
	t.LastUsedAt = optTime(used)
	return t, nil
}

// Tokens lists every token, revoked ones included.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.name, t.scope, COALESCE(re.name, ''), t.created_at,
			t.last_used_at, t.revoked_at
		FROM tokens t LEFT JOIN repos re ON re.id = t.repo_id ORDER BY t.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list tokens: %w", err)
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var (
			t             Token
			created       int64
			used, revoked sql.NullInt64
		)
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &t.Repo, &created, &used, &revoked); err != nil {
			return nil, fmt.Errorf("store: scan token: %w", err)
		}
		t.CreatedAt = time.UnixMilli(created).UTC()
		t.LastUsedAt = optTime(used)
		t.RevokedAt = optTime(revoked)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken disables a token. Revoking twice is not an error.
func (s *Store) RevokeToken(ctx context.Context, id int64, now time.Time) error {
	res, err := s.exec(ctx, `UPDATE tokens SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, now.UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("store: revoke token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func optTime(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.UnixMilli(v.Int64).UTC()
}

func ensureRepo(ctx context.Context, tx *transaction, repo string) (int64, error) {
	id, err := ensureRow(ctx, tx, `SELECT id FROM repos WHERE name = ?`,
		`INSERT INTO repos (name) VALUES (?) ON CONFLICT DO NOTHING`, repo)
	if err != nil {
		return 0, fmt.Errorf("repository: %w", err)
	}
	return id, nil
}

// SuiteRepos returns the repositories that have a suite of this name.
func (s *Store) SuiteRepos(ctx context.Context, suite string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT re.name FROM suites su JOIN repos re ON re.id = su.repo_id
		WHERE su.name = ? ORDER BY re.name`, suite)
	if err != nil {
		return nil, fmt.Errorf("store: suite repos: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// brokenSQL is true when test t.id is BROKEN in any variant. Quarantine
// never mutes such a test, whichever variant failed.
const brokenSQL = `EXISTS (SELECT 1 FROM test_status b WHERE b.test_id = t.id AND b.state = 'BROKEN')`

// TestRef names one test. Repo may be empty when the suite name is unique.
// A TestID, when set, is used instead of the names.
type TestRef struct {
	TestID int64 `json:"-"`

	Repo  string `json:"repo,omitempty"`
	Suite string `json:"suite"`
	Key   string `json:"key"`
}

// FindTest resolves a test reference to its id.
func (s *Store) FindTest(ctx context.Context, ref TestRef) (int64, error) {
	return findTest(ctx, s.db, ref)
}

// queryer is a database or a transaction in it.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func findTest(ctx context.Context, q queryer, ref TestRef) (int64, error) {
	query := `SELECT t.id FROM tests t JOIN suites su ON su.id = t.suite_id JOIN repos re ON re.id = su.repo_id
		WHERE su.name = ? AND t.key = ?`
	args := []any{ref.Suite, ref.Key}
	if ref.TestID != 0 {
		query, args = `SELECT t.id FROM tests t WHERE t.id = ?`, []any{ref.TestID}
	} else if ref.Repo != "" {
		query += ` AND re.name = ?`
		args = append(args, ref.Repo)
	}
	rows, err := q.QueryContext(ctx, query+` LIMIT 2`, args...)
	if err != nil {
		return 0, fmt.Errorf("store: find test: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, fmt.Errorf("store: find test: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: find test: %w", err)
	}
	switch len(ids) {
	case 0:
		return 0, fmt.Errorf("%w: test %q in suite %q", ErrNotFound, ref.Key, ref.Suite)
	case 1:
		return ids[0], nil
	}
	return 0, fmt.Errorf("store: test %q exists in suite %q of more than one repository; name the repository", ref.Key, ref.Suite)
}

// Quarantine modes and sources. ModeMuteKnown is the default: it lets a
// failure with a new error break the build, because that may be a real bug.
const (
	ModeMuteKnown = "mute-known"
	ModeMute      = "mute"
	ModeSkip      = "skip"
	SourceManual  = "manual"
	SourceAuto    = "auto"
)

// ValidMode reports whether mode is a quarantine mode.
func ValidMode(mode string) bool {
	return mode == ModeMuteKnown || mode == ModeMute || mode == ModeSkip
}

// QuarantineEntry is a quarantined test with its identity and the worst
// current state across its variants.
type QuarantineEntry struct {
	TestID    int64  `json:"test_id"`
	Repo      string `json:"repo,omitempty"`
	Suite     string `json:"suite"`
	Key       string `json:"key"`
	Classname string `json:"classname"`
	Name      string `json:"name"`
	File      string `json:"file,omitempty"`
	Mode      string `json:"mode"`
	Source    string `json:"source"`
	Reason    string `json:"reason,omitempty"`
	Owner     string `json:"owner,omitempty"`
	// OwnerGiven is the part of Owner that does not come from CODEOWNERS.
	OwnerGiven string      `json:"-"`
	CreatedAt  time.Time   `json:"created_at"`
	ExpiresAt  time.Time   `json:"expires_at,omitzero"`
	State      score.State `json:"state,omitempty"`
	// KnownFailures are the fingerprints of the errors that ModeMuteKnown
	// mutes. The other modes leave it empty.
	KnownFailures []string `json:"known_failures,omitempty"`
}

// Muted reports whether failures of the test may be ignored at all. A BROKEN
// test is never muted: it fails every time, so muting it would hide a real
// bug.
func (q QuarantineEntry) Muted() bool { return q.State != score.Broken }

// QuarantineRequest adds or updates one quarantine entry.
type QuarantineRequest struct {
	TestRef
	Mode      string
	Source    string
	Reason    string
	Owner     string
	ExpiresAt time.Time
	Actor     string
}

// Quarantine adds a test to quarantine, or updates its entry, and records
// an audit event.
func (s *Store) Quarantine(ctx context.Context, req QuarantineRequest, now time.Time) error {
	if req.Mode == "" {
		req.Mode = ModeMuteKnown
	}
	if !ValidMode(req.Mode) {
		return fmt.Errorf("store: unknown quarantine mode %q", req.Mode)
	}
	if req.Source == "" {
		req.Source = SourceManual
	}
	return s.tx(ctx, func(tx *transaction) error {
		id, err := findTest(ctx, tx, req.TestRef)
		if err != nil {
			return err
		}
		// Changing the owner of an entry must not accept an error that
		// arrived since it was made.
		var accepted bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM quarantine WHERE test_id = ? AND mode = ?
			AND (expires_at IS NULL OR expires_at > ?))`, id, ModeMuteKnown, now.UnixMilli()).Scan(&accepted); err != nil {
			return fmt.Errorf("store: quarantine: %w", err)
		}
		if req.Mode == ModeMuteKnown && !accepted {
			if err := learnRecorded(ctx, tx, id); err != nil {
				return err
			}
		}
		_, err = quarantineTx(ctx, tx, id, req, now)
		return err
	})
}

// quarantineTx keeps created_at when it updates an entry that is in force;
// an expired entry starts over. An automatic request leaves an entry that is
// in force alone, because somebody may have added it just now; it reports
// whether it changed anything.
func quarantineTx(ctx context.Context, tx *transaction, testID int64, req QuarantineRequest, now time.Time) (bool, error) {
	var expires any
	if !req.ExpiresAt.IsZero() {
		expires = req.ExpiresAt.UnixMilli()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO quarantine (test_id, mode, source, reason, owner, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (test_id) DO UPDATE SET mode = excluded.mode, source = excluded.source,
			reason = excluded.reason, owner = excluded.owner, expires_at = excluded.expires_at,
			created_at = CASE WHEN quarantine.expires_at <= excluded.created_at
				THEN excluded.created_at ELSE quarantine.created_at END
		WHERE excluded.source <> 'auto' OR quarantine.expires_at <= excluded.created_at`,
		testID, req.Mode, req.Source, req.Reason, req.Owner, now.UnixMilli(), expires)
	if err != nil {
		return false, fmt.Errorf("store: quarantine: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	return true, audit(ctx, tx, now, req.Actor, "quarantine", testID, fmt.Sprintf("mode=%s source=%s reason=%q", req.Mode, req.Source, req.Reason))
}

// Unquarantine removes a test from quarantine.
func (s *Store) Unquarantine(ctx context.Context, ref TestRef, actor string, now time.Time) error {
	return s.tx(ctx, func(tx *transaction) error {
		id, err := findTest(ctx, tx, ref)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM quarantine WHERE test_id = ?`, id)
		if err != nil {
			return fmt.Errorf("store: unquarantine: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: test %q is not quarantined", ErrNotFound, ref.Key)
		}
		return audit(ctx, tx, now, actor, "unquarantine", id, "")
	})
}

func audit(ctx context.Context, tx *transaction, now time.Time, actor, action string, testID int64, detail string) error {
	if actor == "" {
		actor = "unknown"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events (at, actor, action, test_id, detail) VALUES (?, ?, ?, ?, ?)`,
		now.UnixMilli(), actor, action, testID, detail); err != nil {
		return fmt.Errorf("store: audit: %w", err)
	}
	return nil
}

// QuarantineFilter selects quarantine entries. Expired entries are left out
// unless Expired is set.
type QuarantineFilter struct {
	Repo, Suite string
	TestID      int64
	Expired     bool
}

// QuarantineList lists quarantine entries in suite and key order.
func (s *Store) QuarantineList(ctx context.Context, f QuarantineFilter, now time.Time) ([]QuarantineEntry, error) {
	query := `SELECT q.test_id, re.name, su.name, t.key, t.classname, t.name, t.file, q.mode, q.source, q.reason,
			` + ownerSQL + `, q.owner, q.created_at, q.expires_at,
			COALESCE((SELECT ts.state FROM test_status ts WHERE ts.test_id = q.test_id
				ORDER BY CASE ts.state WHEN 'BROKEN' THEN 0 WHEN 'FLAKY' THEN 1 ELSE 2 END LIMIT 1), '')
		FROM quarantine q
		JOIN tests t ON t.id = q.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id
		WHERE 1 = 1`
	var args []any
	if f.Repo != "" {
		query += ` AND re.name = ?`
		args = append(args, f.Repo)
	}
	if f.Suite != "" {
		query += ` AND su.name = ?`
		args = append(args, f.Suite)
	}
	if f.TestID != 0 {
		query += ` AND q.test_id = ?`
		args = append(args, f.TestID)
	}
	if !f.Expired {
		query += ` AND (q.expires_at IS NULL OR q.expires_at > ?)`
		args = append(args, now.UnixMilli())
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY re.name, su.name, t.key`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list quarantine: %w", err)
	}
	defer rows.Close()
	var out []QuarantineEntry
	for rows.Next() {
		var (
			e       QuarantineEntry
			created int64
			expires sql.NullInt64
			state   string
		)
		if err := rows.Scan(&e.TestID, &e.Repo, &e.Suite, &e.Key, &e.Classname, &e.Name, &e.File, &e.Mode, &e.Source,
			&e.Reason, &e.Owner, &e.OwnerGiven, &created, &expires, &state); err != nil {
			return nil, fmt.Errorf("store: scan quarantine: %w", err)
		}
		e.CreatedAt = time.UnixMilli(created).UTC()
		e.ExpiresAt = optTime(expires)
		e.State = score.State(state)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list quarantine: %w", err)
	}
	return out, s.fillKnown(ctx, out)
}

// AutoQuarantineConfig bounds automatic quarantine.
type AutoQuarantineConfig struct {
	For      time.Duration
	MaxShare float64
	MaxTests int
}

// DefaultAutoQuarantine matches the design: 28 days, at most 2% of a suite
// and never more than 50 tests.
func DefaultAutoQuarantine() AutoQuarantineConfig {
	return AutoQuarantineConfig{For: 28 * 24 * time.Hour, MaxShare: 0.02, MaxTests: 50}
}

// SuiteRef names one suite of a repository.
type SuiteRef struct{ Repo, Suite string }

func (r SuiteRef) String() string { return strings.TrimPrefix(r.Repo+"/"+r.Suite, "/") }

// AutoQuarantineResult reports how many tests were quarantined and the
// suites where the cap stopped it.
type AutoQuarantineResult struct {
	Added     int
	OverLimit []SuiteRef
}

// AutoQuarantine quarantines FLAKY tests that are not quarantined yet, per
// suite, up to the cap. When a suite has more FLAKY tests than the cap
// allows, nothing is added for it: that many flakes signal a systemic
// failure that should be looked at, not hidden.
func (s *Store) AutoQuarantine(ctx context.Context, cfg AutoQuarantineConfig, now time.Time) (AutoQuarantineResult, error) {
	var res AutoQuarantineResult
	err := s.tx(ctx, func(tx *transaction) error {
		res = AutoQuarantineResult{}
		if _, err := tx.ExecContext(ctx, `DELETE FROM over_limit_suites`); err != nil {
			return fmt.Errorf("store: auto-quarantine: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT su.id, re.name, su.name,
				(SELECT COUNT(DISTINCT ts.test_id) FROM test_status ts JOIN tests t2 ON t2.id = ts.test_id
					WHERE t2.suite_id = su.id AND ts.state <> 'INACTIVE'),
				(SELECT COUNT(*) FROM quarantine q JOIN tests t3 ON t3.id = q.test_id
					WHERE t3.suite_id = su.id AND q.source = 'auto' AND (q.expires_at IS NULL OR q.expires_at > ?))
			FROM suites su JOIN repos re ON re.id = su.repo_id`, now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: auto-quarantine suites: %w", err)
		}
		type suite struct {
			id            int64
			ref           SuiteRef
			active, autoQ int
		}
		var suites []suite
		for rows.Next() {
			var su suite
			if err := rows.Scan(&su.id, &su.ref.Repo, &su.ref.Suite, &su.active, &su.autoQ); err != nil {
				rows.Close()
				return fmt.Errorf("store: auto-quarantine scan: %w", err)
			}
			suites = append(suites, su)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, su := range suites {
			candidates, err := flakyUnquarantined(ctx, tx, su.id, now)
			if err != nil {
				return err
			}
			if len(candidates) == 0 {
				continue
			}
			// At least one, so a small suite with a single flake is not
			// reported as a systemic failure.
			limit := min(max(1, int(float64(su.active)*cfg.MaxShare)), cfg.MaxTests)
			if su.autoQ+len(candidates) > limit {
				res.OverLimit = append(res.OverLimit, su.ref)
				if _, err := tx.ExecContext(ctx, `INSERT INTO over_limit_suites (suite_id) VALUES (?)`, su.id); err != nil {
					return fmt.Errorf("store: auto-quarantine: %w", err)
				}
				continue
			}
			for _, id := range candidates {
				req := QuarantineRequest{Mode: ModeMuteKnown, Source: SourceAuto, Reason: "FLAKY", Actor: "auto",
					ExpiresAt: now.Add(cfg.For)}
				added, err := quarantineTx(ctx, tx, id, req, now)
				if err != nil {
					return err
				}
				if added {
					res.Added++
				}
			}
		}
		return nil
	})
	return res, err
}

func flakyUnquarantined(ctx context.Context, tx *transaction, suiteID int64, now time.Time) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ts.test_id FROM test_status ts JOIN tests t ON t.id = ts.test_id
		WHERE t.suite_id = ? AND ts.state = 'FLAKY'
			AND NOT EXISTS (SELECT 1 FROM test_status b WHERE b.test_id = ts.test_id AND b.state = 'BROKEN')
			AND NOT EXISTS (SELECT 1 FROM quarantine q WHERE q.test_id = ts.test_id
				AND (q.expires_at IS NULL OR q.expires_at > ?))
		ORDER BY ts.test_id`, suiteID, now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: flaky candidates: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
