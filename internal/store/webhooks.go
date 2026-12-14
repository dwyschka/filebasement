package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Webhook is an outbound HTTP call fired by run events.
type Webhook struct {
	ID        int64
	Name      string
	URL       string
	Secret    string
	Events    []string
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// WebhookEvents lists the events a webhook may subscribe to.
var WebhookEvents = []struct{ Value, Label string }{
	{"run.queued", "Run queued"},
	{"run.started", "Run started"},
	{"run.success", "Run succeeded"},
	{"run.failed", "Run failed"},
}

func scanWebhook(row interface{ Scan(...any) error }) (*Webhook, error) {
	var (
		w       Webhook
		raw     string
		enabled int
		created string
		updated string
	)
	if err := row.Scan(&w.ID, &w.Name, &w.URL, &w.Secret, &raw, &enabled, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	for _, e := range strings.Split(raw, ",") {
		if e = strings.TrimSpace(e); e != "" {
			w.Events = append(w.Events, e)
		}
	}
	w.Enabled = enabled == 1
	w.CreatedAt = ParseTime(created)
	w.UpdatedAt = ParseTime(updated)
	return &w, nil
}

const webhookColumns = `id, name, url, secret, events, enabled, created_at, updated_at`

// ListWebhooks returns every webhook.
func (s *Store) ListWebhooks(ctx context.Context) ([]*Webhook, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+webhookColumns+` FROM webhooks ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Webhook
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WebhookByID loads one webhook.
func (s *Store) WebhookByID(ctx context.Context, id int64) (*Webhook, error) {
	return scanWebhook(s.db.QueryRowContext(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE id = ?`, id))
}

// EnabledWebhooks returns the webhooks that may fire.
func (s *Store) EnabledWebhooks(ctx context.Context) ([]*Webhook, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE enabled = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Webhook
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CreateWebhook inserts a webhook.
func (s *Store) CreateWebhook(ctx context.Context, name, url, secret string, events []string, enabled bool) (*Webhook, error) {
	now := Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO webhooks (name, url, secret, events, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, strings.TrimSpace(name), strings.TrimSpace(url), secret,
		strings.Join(events, ","), bit(enabled), now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.WebhookByID(ctx, id)
}

// UpdateWebhook writes a webhook.
func (s *Store) UpdateWebhook(ctx context.Context, id int64, name, url, secret string, events []string, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE webhooks SET name = ?, url = ?, secret = ?, events = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(name), strings.TrimSpace(url), secret, strings.Join(events, ","), bit(enabled), Now(), id)
	return err
}

// DeleteWebhook removes a webhook.
func (s *Store) DeleteWebhook(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	return err
}
