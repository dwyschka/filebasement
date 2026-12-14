package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Remote is an SSH endpoint the runner may copy to or from.
type Remote struct {
	ID            int64
	Name          string
	Description   string
	Host          string
	Port          int
	Username      string
	AuthType      string // key | password | agent
	PrivateKey    string // sealed
	Password      string // sealed
	Path          string // default base path
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CreatedBy     int64
	CreatedByName string
}

// Address renders user@host:port for display.
func (r Remote) Address() string {
	return r.Username + "@" + r.Host + ":" + itoa(r.Port)
}

// AuthLabel names the authentication method for the UI.
func (r Remote) AuthLabel() string {
	switch r.AuthType {
	case "password":
		return "Password"
	case "agent":
		return "SSH agent"
	default:
		return "Private key"
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

const remoteColumns = `r.id, r.name, r.description, r.host, r.port, r.username, r.auth_type, r.private_key, r.password, r.path,
	r.created_at, r.updated_at, COALESCE(r.created_by, 0), COALESCE(u.name, '')`

func scanRemote(row interface{ Scan(...any) error }) (*Remote, error) {
	var (
		r                Remote
		created, updated string
	)
	err := row.Scan(&r.ID, &r.Name, &r.Description, &r.Host, &r.Port, &r.Username, &r.AuthType,
		&r.PrivateKey, &r.Password, &r.Path, &created, &updated, &r.CreatedBy, &r.CreatedByName)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.CreatedAt = ParseTime(created)
	r.UpdatedAt = ParseTime(updated)
	return &r, nil
}

// ListRemotes returns every endpoint with its creator's name.
func (s *Store) ListRemotes(ctx context.Context) ([]*Remote, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+remoteColumns+` FROM remotes r
		LEFT JOIN users u ON u.id = r.created_by ORDER BY r.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Remote
	for rows.Next() {
		r, err := scanRemote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RemoteByID loads one endpoint.
func (s *Store) RemoteByID(ctx context.Context, id int64) (*Remote, error) {
	return scanRemote(s.db.QueryRowContext(ctx, `SELECT `+remoteColumns+` FROM remotes r
		LEFT JOIN users u ON u.id = r.created_by WHERE r.id = ?`, id))
}

// RemoteInput carries the editable fields of an endpoint.
type RemoteInput struct {
	Name        string
	Description string
	Host        string
	Port        int
	Username    string
	AuthType    string
	PrivateKey  string // sealed, empty keeps the stored one on update
	Password    string // sealed, empty keeps the stored one on update
	Path        string
	ClearSecret bool
	CreatedBy   int64
}

// CreateRemote inserts an endpoint.
func (s *Store) CreateRemote(ctx context.Context, in RemoteInput) (*Remote, error) {
	now := Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO remotes
		(name, description, host, port, username, auth_type, private_key, password, path, created_at, updated_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), strings.TrimSpace(in.Host), in.Port,
		strings.TrimSpace(in.Username), in.AuthType, in.PrivateKey, in.Password, strings.TrimSpace(in.Path), now, now, nullInt(in.CreatedBy))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.RemoteByID(ctx, id)
}

// UpdateRemote writes an endpoint; empty secrets are preserved.
func (s *Store) UpdateRemote(ctx context.Context, id int64, in RemoteInput) error {
	sets := []string{"name = ?", "description = ?", "host = ?", "port = ?", "username = ?", "auth_type = ?", "path = ?", "updated_at = ?"}
	args := []any{strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), strings.TrimSpace(in.Host), in.Port,
		strings.TrimSpace(in.Username), in.AuthType, strings.TrimSpace(in.Path), Now()}
	if in.PrivateKey != "" || in.ClearSecret {
		sets = append(sets, "private_key = ?")
		args = append(args, in.PrivateKey)
	}
	if in.Password != "" || in.ClearSecret {
		sets = append(sets, "password = ?")
		args = append(args, in.Password)
	}
	args = append(args, id)
	_, err := s.db.ExecContext(ctx, `UPDATE remotes SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	return err
}

// DeleteRemote removes an endpoint; jobs pointing at it lose their target.
func (s *Store) DeleteRemote(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM remotes WHERE id = ?`, id)
	return err
}

// RemoteUsage counts the sync jobs that reference an endpoint.
func (s *Store) RemoteUsage(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_jobs WHERE source_remote_id = ? OR destination_remote_id = ?`, id, id).Scan(&n)
	return n, err
}
