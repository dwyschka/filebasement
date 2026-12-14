package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Session is a signed-in browser session.
type Session struct {
	ID         int64
	TokenHash  string
	UserID     int64
	CSRFToken  string
	IP         string
	UserAgent  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
}

// CreateSession stores a session row for a token hash.
func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash, csrf, ip, agent string, ttl time.Duration) (*Session, error) {
	now := time.Now().UTC()
	expires := now.Add(ttl)
	res, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, csrf_token, ip, user_agent, created_at, last_seen_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, csrf, ip, agent, FormatTime(now), FormatTime(now), FormatTime(expires))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Session{ID: id, TokenHash: tokenHash, UserID: userID, CSRFToken: csrf, IP: ip, UserAgent: agent, CreatedAt: now, LastSeenAt: now, ExpiresAt: expires}, nil
}

// SessionByToken resolves a session and its user in one round trip.
func (s *Store) SessionByToken(ctx context.Context, tokenHash string) (*Session, *User, error) {
	var (
		sess    Session
		created string
		seen    string
		expires string
	)
	err := s.db.QueryRowContext(ctx, `SELECT id, token_hash, user_id, csrf_token, ip, user_agent, created_at, last_seen_at, expires_at
		FROM sessions WHERE token_hash = ?`, tokenHash).
		Scan(&sess.ID, &sess.TokenHash, &sess.UserID, &sess.CSRFToken, &sess.IP, &sess.UserAgent, &created, &seen, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	sess.CreatedAt = ParseTime(created)
	sess.LastSeenAt = ParseTime(seen)
	sess.ExpiresAt = ParseTime(expires)
	if time.Now().After(sess.ExpiresAt) {
		s.invalidateSession(ctx, sess.ID)
		return nil, nil, ErrNotFound
	}
	user, err := s.UserByID(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if !user.IsActive {
		return nil, nil, ErrNotFound
	}
	return &sess, user, nil
}

// TouchSession refreshes the last-seen stamp (at most once a minute).
func (s *Store) TouchSession(ctx context.Context, id int64, lastSeen time.Time) error {
	if time.Since(lastSeen) < time.Minute {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, Now(), id)
	return err
}

func (s *Store) invalidateSession(ctx context.Context, id int64) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
}

// DeleteSession signs one session out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteOtherSessions signs out every other browser of a user.
func (s *Store) DeleteOtherSessions(ctx context.Context, userID int64, keepToken string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, userID, keepToken)
	return err
}

// PurgeExpiredSessions removes stale rows; called periodically.
func (s *Store) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, Now())
	return err
}

// CountSessions reports active sessions for a user.
func (s *Store) CountSessions(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = ? AND expires_at > ?`, userID, Now()).Scan(&n)
	return n, err
}
