package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// NotificationChannel is an outbound destination for run results.
type NotificationChannel struct {
	ID        int64
	Name      string
	Type      string
	Config    ChannelConfig
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ChannelConfig is the JSON payload of a channel; Sensitive fields are sealed.
type ChannelConfig struct {
	URL       string `json:"url,omitempty"`
	Secret    string `json:"secret,omitempty"` // sealed
	ChatID    string `json:"chat_id,omitempty"`
	Recipient string `json:"recipient,omitempty"`
	Priority  int    `json:"priority,omitempty"`
}

// ChannelTypes lists the supported channel kinds with display names.
var ChannelTypes = []struct{ Value, Label string }{
	{"webhook", "Webhook"},
	{"slack", "Slack"},
	{"discord", "Discord"},
	{"telegram", "Telegram"},
	{"gotify", "Gotify"},
	{"ntfy", "ntfy"},
	{"email", "Email"},
}

// ChannelTypeLabel resolves a stored type to its display name.
func ChannelTypeLabel(t string) string {
	for _, ct := range ChannelTypes {
		if ct.Value == t {
			return ct.Label
		}
	}
	return t
}

func scanChannel(row interface{ Scan(...any) error }) (*NotificationChannel, error) {
	var (
		c       NotificationChannel
		raw     string
		enabled int
		created string
		updated string
	)
	if err := row.Scan(&c.ID, &c.Name, &c.Type, &raw, &enabled, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.Config); err != nil {
			return nil, fmt.Errorf("channel %d config: %w", c.ID, err)
		}
	}
	c.Enabled = enabled == 1
	c.CreatedAt = ParseTime(created)
	c.UpdatedAt = ParseTime(updated)
	return &c, nil
}

const channelColumns = `id, name, type, config, enabled, created_at, updated_at`

// ListChannels returns every channel.
func (s *Store) ListChannels(ctx context.Context) ([]*NotificationChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelColumns+` FROM notification_channels ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*NotificationChannel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ChannelByID loads one channel.
func (s *Store) ChannelByID(ctx context.Context, id int64) (*NotificationChannel, error) {
	return scanChannel(s.db.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM notification_channels WHERE id = ?`, id))
}

// ChannelsForJob returns the channels selected on a job.
func (s *Store) ChannelsForJob(ctx context.Context, jobID int64) ([]*NotificationChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.name, c.type, c.config, c.enabled, c.created_at, c.updated_at
		FROM notification_channels c
		JOIN sync_job_channels jc ON jc.channel_id = c.id
		WHERE jc.sync_job_id = ? ORDER BY c.name COLLATE NOCASE`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*NotificationChannel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateChannel inserts a channel.
func (s *Store) CreateChannel(ctx context.Context, name, kind, config string, enabled bool) (*NotificationChannel, error) {
	now := Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO notification_channels (name, type, config, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`, strings.TrimSpace(name), kind, config, bit(enabled), now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.ChannelByID(ctx, id)
}

// UpdateChannel writes a channel.
func (s *Store) UpdateChannel(ctx context.Context, id int64, name, kind, config string, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_channels SET name = ?, type = ?, config = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(name), kind, config, bit(enabled), Now(), id)
	return err
}

// DeleteChannel removes a channel.
func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = ?`, id)
	return err
}

// ChannelUsage counts the jobs that notify through a channel.
func (s *Store) ChannelUsage(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_job_channels WHERE channel_id = ?`, id).Scan(&n)
	return n, err
}
