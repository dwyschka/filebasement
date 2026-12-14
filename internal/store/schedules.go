package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Schedule is a cron expression that triggers a sync job.
type Schedule struct {
	ID            int64
	SyncJobID     int64
	Name          string
	Cron          string
	Enabled       bool
	LastRunAt     time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CreatedBy     int64
	CreatedByName string

	JobName string
}

const scheduleColumns = `s.id, s.sync_job_id, s.name, s.cron, s.enabled, COALESCE(s.last_run_at, ''),
	s.created_at, s.updated_at, COALESCE(s.created_by, 0), COALESCE(u.name, ''), COALESCE(j.name, '')`

const scheduleJoins = ` FROM schedules s
	LEFT JOIN users u ON u.id = s.created_by
	LEFT JOIN sync_jobs j ON j.id = s.sync_job_id`

func scanSchedule(row interface{ Scan(...any) error }) (*Schedule, error) {
	var (
		sc                    Schedule
		enabled               int
		lastRun, created, upd string
	)
	err := row.Scan(&sc.ID, &sc.SyncJobID, &sc.Name, &sc.Cron, &enabled, &lastRun, &created, &upd,
		&sc.CreatedBy, &sc.CreatedByName, &sc.JobName)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	sc.Enabled = enabled == 1
	sc.LastRunAt = ParseTime(lastRun)
	sc.CreatedAt = ParseTime(created)
	sc.UpdatedAt = ParseTime(upd)
	return &sc, nil
}

// SchedulesForJob returns the schedules of one job.
func (s *Store) SchedulesForJob(ctx context.Context, jobID int64) ([]*Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+scheduleColumns+scheduleJoins+` WHERE s.sync_job_id = ? ORDER BY s.id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// AllSchedules lists every schedule with its job name.
func (s *Store) AllSchedules(ctx context.Context) ([]*Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+scheduleColumns+scheduleJoins+` ORDER BY s.cron`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ActiveSchedules lists the enabled schedules of enabled jobs.
func (s *Store) ActiveSchedules(ctx context.Context) ([]*Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+scheduleColumns+scheduleJoins+`
		WHERE s.enabled = 1 AND j.enabled = 1 ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ScheduleByID loads one schedule.
func (s *Store) ScheduleByID(ctx context.Context, id int64) (*Schedule, error) {
	return scanSchedule(s.db.QueryRowContext(ctx, `SELECT `+scheduleColumns+scheduleJoins+` WHERE s.id = ?`, id))
}

// CreateSchedule inserts a schedule.
func (s *Store) CreateSchedule(ctx context.Context, jobID int64, name, cronExpr string, enabled bool, createdBy int64) (*Schedule, error) {
	now := Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO schedules (sync_job_id, name, cron, enabled, created_at, updated_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, jobID, strings.TrimSpace(name), strings.TrimSpace(cronExpr), bit(enabled), now, now, nullInt(createdBy))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.ScheduleByID(ctx, id)
}

// UpdateSchedule writes a schedule.
func (s *Store) UpdateSchedule(ctx context.Context, id int64, name, cronExpr string, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE schedules SET name = ?, cron = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(name), strings.TrimSpace(cronExpr), bit(enabled), Now(), id)
	return err
}

// DeleteSchedule removes one schedule.
func (s *Store) DeleteSchedule(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, id)
	return err
}

// TouchSchedule records when a schedule last fired.
func (s *Store) TouchSchedule(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE schedules SET last_run_at = ? WHERE id = ?`, Now(), id)
	return err
}
