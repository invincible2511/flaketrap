package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// sessionPrefix keeps session secrets apart from API tokens, so neither is
// accepted in place of the other.
const sessionPrefix = "fts_"

// CreateSession starts a UI session for a token and returns its secret,
// which only the browser keeps.
func (s *Store) CreateSession(ctx context.Context, tokenID int64, now, expires time.Time) (string, error) {
	secret, err := newSecret(sessionPrefix)
	if err != nil {
		return "", err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sessions (hash, token_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashToken(secret), tokenID, now.UnixMilli(), expires.UnixMilli()); err != nil {
		return "", fmt.Errorf("store: create session: %w", err)
	}
	return secret, nil
}

// VerifySession returns the token behind a live session, or ErrNotFound
// when the session ended or its token was revoked.
func (s *Store) VerifySession(ctx context.Context, secret string, now time.Time) (Token, error) {
	if !strings.HasPrefix(secret, sessionPrefix) {
		return Token{}, ErrNotFound
	}
	return s.liveToken(ctx, now, `t.id = (SELECT token_id FROM sessions WHERE hash = ? AND expires_at > ?)`,
		hashToken(secret), now.UnixMilli())
}

// EndSession signs one browser out. Ending an unknown session is not an
// error.
func (s *Store) EndSession(ctx context.Context, secret string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = ?`, hashToken(secret)); err != nil {
		return fmt.Errorf("store: end session: %w", err)
	}
	return nil
}

// EndSessions signs out every browser that used the token and returns how
// many sessions, expired ones included, it deleted.
func (s *Store) EndSessions(ctx context.Context, tokenID int64) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tokens WHERE id = ?`, tokenID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: end sessions: %w", err)
	}
	if n == 0 {
		return 0, ErrNotFound
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_id = ?`, tokenID)
	if err != nil {
		return 0, fmt.Errorf("store: end sessions: %w", err)
	}
	return res.RowsAffected()
}

// PruneSessions deletes expired sessions.
func (s *Store) PruneSessions(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: prune sessions: %w", err)
	}
	return nil
}
