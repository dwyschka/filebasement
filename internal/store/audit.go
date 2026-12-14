package store

import (
	"context"
	"strings"
	"time"
)

// AuditEntry is one line of the activity log: who did what, when.
type AuditEntry struct {
	ID         int64
	UserID     int64
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	Summary    string
	Metadata   string
	IP         string
	UserAgent  string
	CreatedAt  time.Time
	UserName   string
	UserEmail  string
}

// Audit records an action. A nil error means the write failed silently in the
// caller's flow, so callers should log it without aborting the request.
func (s *Store) Audit(ctx context.Context, e *AuditEntry) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit_logs
		(user_id, actor, action, entity_type, entity_id, summary, metadata, ip, user_agent, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullInt(e.UserID), e.Actor, e.Action, e.EntityType, e.EntityID, e.Summary, e.Metadata, e.IP, e.UserAgent, FormatTime(e.CreatedAt))
	return err
}

// AuditFilter narrows the activity log.
type AuditFilter struct {
	Search     string
	Action     string
	EntityType string
	UserID     int64
	Limit      int
	Offset     int
}

const auditColumns = `a.id, COALESCE(a.user_id, 0), a.actor, a.action, a.entity_type, a.entity_id, a.summary,
	a.metadata, a.ip, a.user_agent, a.created_at, COALESCE(u.name, ''), COALESCE(u.email, '')`

const auditJoins = ` FROM audit_logs a LEFT JOIN users u ON u.id = a.user_id`

// ListAudit returns a page of the activity log and the total count.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]*AuditEntry, int, error) {
	where := []string{"1 = 1"}
	args := []any{}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, "(a.summary LIKE ? OR a.actor LIKE ? OR a.action LIKE ? OR a.entity_id LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like, like)
	}
	if f.Action != "" && f.Action != "all" {
		where = append(where, "a.action = ?")
		args = append(args, f.Action)
	}
	if f.EntityType != "" && f.EntityType != "all" {
		where = append(where, "a.entity_type = ?")
		args = append(args, f.EntityType)
	}
	if f.UserID > 0 {
		where = append(where, "a.user_id = ?")
		args = append(args, f.UserID)
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs a WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+auditColumns+auditJoins+` WHERE `+clause+` ORDER BY a.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*AuditEntry
	for rows.Next() {
		var e AuditEntry
		var created string
		if err := rows.Scan(&e.ID, &e.UserID, &e.Actor, &e.Action, &e.EntityType, &e.EntityID, &e.Summary,
			&e.Metadata, &e.IP, &e.UserAgent, &created, &e.UserName, &e.UserEmail); err != nil {
			return nil, 0, err
		}
		e.CreatedAt = ParseTime(created)
		out = append(out, &e)
	}
	return out, total, rows.Err()
}

// RecentAudit returns the newest entries for the dashboard.
func (s *Store) RecentAudit(ctx context.Context, limit int) ([]*AuditEntry, error) {
	entries, _, err := s.ListAudit(ctx, AuditFilter{Limit: limit})
	return entries, err
}

// AuditActions lists the distinct actions recorded so far (filter dropdown).
func (s *Store) AuditActions(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT action FROM audit_logs ORDER BY action`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
