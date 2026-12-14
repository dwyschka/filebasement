package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Role is a user's permission level.
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
	RoleViewer   Role = "viewer"
)

// Roles lists every assignable role, strongest first.
var Roles = []Role{RoleAdmin, RoleOperator, RoleViewer}

// ParseRole validates a role coming from a form or the API.
func ParseRole(s string) (Role, bool) {
	switch Role(strings.ToLower(strings.TrimSpace(s))) {
	case RoleAdmin:
		return RoleAdmin, true
	case RoleOperator:
		return RoleOperator, true
	case RoleViewer:
		return RoleViewer, true
	}
	return "", false
}

// Label is the human readable role name.
func (r Role) Label() string {
	switch r {
	case RoleAdmin:
		return "Administrator"
	case RoleOperator:
		return "Operator"
	case RoleViewer:
		return "Viewer"
	}
	return string(r)
}

// IsAdmin reports whether the role may administer users and configuration.
func (r Role) IsAdmin() bool { return r == RoleAdmin }

// CanWrite reports whether the role may create and change sync jobs and
// trigger runs.
func (r Role) CanWrite() bool { return r == RoleAdmin || r == RoleOperator }

// User is an account that can sign in to the web interface.
type User struct {
	ID           int64
	Name         string
	Email        string
	PasswordHash string
	Role         Role
	IsActive     bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastLoginAt  time.Time
}

// Initials is used by the avatar in the sidebar.
func (u User) Initials() string {
	parts := strings.Fields(u.Name)
	if len(parts) == 0 {
		if u.Email == "" {
			return "?"
		}
		return strings.ToUpper(u.Email[:1])
	}
	if len(parts) == 1 {
		r := []rune(parts[0])
		if len(r) > 1 {
			return strings.ToUpper(string(r[:2]))
		}
		return strings.ToUpper(parts[0])
	}
	return strings.ToUpper(string([]rune(parts[0])[0]) + string([]rune(parts[len(parts)-1])[0]))
}

const userColumns = `id, name, email, password_hash, role, is_active, created_at, updated_at, last_login_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var (
		u        User
		role     string
		active   int
		created  string
		updated  string
		lastSeen sql.NullString
	)
	err := row.Scan(&u.ID, &u.Name, &u.Email, &u.PasswordHash, &role, &active, &created, &updated, &lastSeen)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Role = Role(role)
	u.IsActive = active == 1
	u.CreatedAt = ParseTime(created)
	u.UpdatedAt = ParseTime(updated)
	u.LastLoginAt = ParseTime(nullableString(lastSeen))
	return &u, nil
}

// CountUsers returns how many accounts exist, which drives first-run setup.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// ListUsers returns every account ordered by name.
func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserByID loads one account.
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

// UserByEmail loads one account by its (lowercase) email.
func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ?`, normalizeEmail(email)))
}

// normalizeEmail keeps the unique index case-insensitive.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// HashPassword produces a bcrypt hash for storage.
func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

// CheckPassword compares a plaintext password with a stored hash.
func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

// CreateUser inserts an account and hashes the given password.
func (s *Store) CreateUser(ctx context.Context, name, email, password string, role Role) (*User, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO users (name, email, password_hash, role, is_active, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, ?)`, strings.TrimSpace(name), normalizeEmail(email), hash, string(role), now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

// CreateUserWithHash inserts an account with an already hashed password.
func (s *Store) CreateUserWithHash(ctx context.Context, name, email, hash string, role Role, active bool) (*User, error) {
	now := Now()
	activeInt := 0
	if active {
		activeInt = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO users (name, email, password_hash, role, is_active, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, strings.TrimSpace(name), normalizeEmail(email), hash, string(role), activeInt, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

// UpdateUser writes the editable fields of an account. An empty password
// leaves the current hash untouched.
func (s *Store) UpdateUser(ctx context.Context, id int64, name, email string, role Role, active bool, password string) error {
	activeInt := 0
	if active {
		activeInt = 1
	}
	if password != "" {
		hash, err := HashPassword(password)
		if err != nil {
			return err
		}
		_, err = s.db.ExecContext(ctx, `UPDATE users SET name = ?, email = ?, role = ?, is_active = ?, password_hash = ?, updated_at = ? WHERE id = ?`,
			strings.TrimSpace(name), normalizeEmail(email), string(role), activeInt, hash, Now(), id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET name = ?, email = ?, role = ?, is_active = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(name), normalizeEmail(email), string(role), activeInt, Now(), id)
	return err
}

// SetUserPassword replaces a password hash.
func (s *Store) SetUserPassword(ctx context.Context, id int64, plain string) error {
	hash, err := HashPassword(plain)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, Now(), id)
	return err
}

// TouchLogin records a successful sign-in.
func (s *Store) TouchLogin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, Now(), id)
	return err
}

// DeleteUser removes an account. The last admin cannot be deleted.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	var admins int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND is_active = 1`).Scan(&admins); err != nil {
		return err
	}
	u, err := s.UserByID(ctx, id)
	if err != nil {
		return err
	}
	if u.Role == RoleAdmin && admins <= 1 {
		return errors.New("cannot delete the last administrator")
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

// CountAdmins reports the number of active administrators.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND is_active = 1`).Scan(&n)
	return n, err
}
