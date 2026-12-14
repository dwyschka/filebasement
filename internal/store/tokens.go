package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/filebasement/filebasement/internal/crypt"
)

// APIToken is a bearer token that authorises the REST API.
type APIToken struct {
	ID         int64
	UserID     int64
	Name       string
	Prefix     string
	TokenHash  string
	LastUsedAt time.Time
	ExpiresAt  time.Time
	CreatedAt  time.Time
	UserName   string
	UserEmail  string
}

// GenerateAPIToken returns a plaintext token and the row that stores its hash.
// The plaintext is only ever shown once, right after creation.
func (s *Store) GenerateAPIToken(ctx context.Context, userID int64, name string, expiresAt time.Time) (string, *APIToken, error) {
	secret := "fbt_" + crypt.RandomToken(32)
	prefix := secret[:12]
	now := Now()
	var expires any
	if !expiresAt.IsZero() {
		expires = FormatTime(expiresAt)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, prefix, token_hash, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, userID, strings.TrimSpace(name), prefix, crypt.HashToken(secret), expires, now)
	if err != nil {
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	tok, err := s.APITokenByID(ctx, id)
	if err != nil {
		return "", nil, err
	}
	return secret, tok, nil
}

const tokenColumns = `t.id, t.user_id, t.name, t.prefix, t.token_hash, COALESCE(t.last_used_at, ''), COALESCE(t.expires_at, ''),
	t.created_at, COALESCE(u.name, ''), COALESCE(u.email, '')`

func scanToken(row interface{ Scan(...any) error }) (*APIToken, error) {
	var (
		t                 APIToken
		lastUsed, expires string
		created           string
	)
	if err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.TokenHash, &lastUsed, &expires, &created, &t.UserName, &t.UserEmail); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.LastUsedAt = ParseTime(lastUsed)
	t.ExpiresAt = ParseTime(expires)
	t.CreatedAt = ParseTime(created)
	return &t, nil
}

// ListAPITokens returns every token with its owner.
func (s *Store) ListAPITokens(ctx context.Context) ([]*APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM api_tokens t
		LEFT JOIN users u ON u.id = t.user_id ORDER BY t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// APITokenByID loads one token row.
func (s *Store) APITokenByID(ctx context.Context, id int64) (*APIToken, error) {
	return scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM api_tokens t
		LEFT JOIN users u ON u.id = t.user_id WHERE t.id = ?`, id))
}

// UserForAPIToken resolves the owner of a presented bearer token.
func (s *Store) UserForAPIToken(ctx context.Context, secret string) (*User, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM api_tokens t
		LEFT JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, crypt.HashToken(secret)))
	if err != nil {
		return nil, err
	}
	if !t.ExpiresAt.IsZero() && time.Now().After(t.ExpiresAt) {
		return nil, ErrNotFound
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, Now(), t.ID)
	user, err := s.UserByID(ctx, t.UserID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive {
		return nil, ErrNotFound
	}
	return user, nil
}

// DeleteAPIToken removes a token.
func (s *Store) DeleteAPIToken(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	return err
}

// --- settings --------------------------------------------------------------

// Setting reads one application setting.
func (s *Store) Setting(ctx context.Context, key, fallback string) string {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err != nil {
		return fallback
	}
	return v
}

// SetSetting writes one application setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Settings reads every setting at once.
func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
