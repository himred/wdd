package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Session is a login of a user, found by the hash of its cookie token.
type Session struct {
	User    *User
	SeenAt  time.Time
	Expires time.Time
}

// CreateSession stores a new session and removes the expired ones.
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID int64, expires time.Time, ip, agent string) error {
	t := now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, t); err != nil {
		return err
	}
	if len(agent) > 200 {
		agent = agent[:200]
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, created_at, seen_at, expires_at, ip, agent) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, t, t, expires.Unix(), ip, agent)
	return err
}

// SessionUser returns the session of a token hash, if it is valid and its
// user enabled.
func (s *Store) SessionUser(ctx context.Context, tokenHash string) (*Session, error) {
	var uid, seen, expires int64
	err := s.db.QueryRowContext(ctx,
		`SELECT s.user_id, s.seen_at, s.expires_at FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ? AND u.enabled = 1`, tokenHash, now()).Scan(&uid, &seen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u, err := s.User(ctx, uid)
	if err != nil {
		return nil, err
	}
	return &Session{User: u, SeenAt: time.Unix(seen, 0), Expires: time.Unix(expires, 0)}, nil
}

// TouchSession records a use of the session and pushes back its end.
func (s *Store) TouchSession(ctx context.Context, tokenHash string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET seen_at = ?, expires_at = ? WHERE token_hash = ?`,
		now(), expires.Unix(), tokenHash)
	return err
}

// DeleteSession ends a session (logout).
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteUserSessions ends the sessions of a user but keep (a token hash, or "").
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64, keep string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, userID, keep)
	return err
}
