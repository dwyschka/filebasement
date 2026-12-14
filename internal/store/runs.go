package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"
)

// Run statuses.
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunSuccess   = "success"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

// Run triggers.
const (
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
	TriggerWebhook  = "webhook"
	TriggerAPI      = "api"
)

// Run is one execution of a sync job.
type Run struct {
	ID                int64
	SyncJobID         int64
	ScheduleID        int64
	Trigger           string
	Status            string
	DryRun            bool
	TriggeredByUserID int64
	TriggeredByLabel  string
	Command           string
	QueuedAt          time.Time
	StartedAt         time.Time
	FinishedAt        time.Time
	DurationMS        int64
	ExitCode          *int
	FilesTransferred  int64
	BytesTransferred  int64
	ErrorMessage      string
	Log               string

	JobName     string
	TriggeredBy string
}

// Duration renders a run length for the tables.
func (r *Run) Duration() time.Duration {
	if r.DurationMS > 0 {
		return time.Duration(r.DurationMS) * time.Millisecond
	}
	if !r.StartedAt.IsZero() {
		end := r.FinishedAt
		if end.IsZero() {
			end = time.Now()
		}
		return end.Sub(r.StartedAt)
	}
	return 0
}

const runColumns = `r.id, r.sync_job_id, COALESCE(r.schedule_id, 0), r.trigger, r.status, r.dry_run,
	COALESCE(r.triggered_by_user_id, 0), r.triggered_by_label, r.command, r.queued_at,
	COALESCE(r.started_at, ''), COALESCE(r.finished_at, ''), r.duration_ms, r.exit_code,
	r.files_transferred, r.bytes_transferred, r.error_message, COALESCE(j.name, ''), COALESCE(u.name, '')`

const runJoins = ` FROM runs r
	LEFT JOIN sync_jobs j ON j.id = r.sync_job_id
	LEFT JOIN users u ON u.id = r.triggered_by_user_id`

func scanRun(row interface{ Scan(...any) error }, withLog bool) (*Run, error) {
	var (
		r        Run
		dry      int
		queued   string
		started  string
		finished string
		exit     sql.NullInt64
	)
	cols := []any{&r.ID, &r.SyncJobID, &r.ScheduleID, &r.Trigger, &r.Status, &dry,
		&r.TriggeredByUserID, &r.TriggeredByLabel, &r.Command, &queued,
		&started, &finished, &r.DurationMS, &exit,
		&r.FilesTransferred, &r.BytesTransferred, &r.ErrorMessage, &r.JobName, &r.TriggeredBy}
	if withLog {
		cols = append(cols, &r.Log)
	}
	if err := row.Scan(cols...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.DryRun = dry == 1
	r.QueuedAt = ParseTime(queued)
	r.StartedAt = ParseTime(started)
	r.FinishedAt = ParseTime(finished)
	if exit.Valid {
		v := int(exit.Int64)
		r.ExitCode = &v
	}
	return &r, nil
}

// RunFilter narrows the runs list.
type RunFilter struct {
	JobID  int64
	Status string
	Limit  int
	Offset int
}

// CreateRun queues a run and returns it.
func (s *Store) CreateRun(ctx context.Context, jobID, scheduleID int64, trigger, status string, dryRun bool, userID int64, label, command string) (*Run, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO runs
		(sync_job_id, schedule_id, trigger, status, dry_run, triggered_by_user_id, triggered_by_label, command, queued_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		jobID, nullInt(scheduleID), trigger, status, bit(dryRun), nullInt(userID), label, command, Now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.RunByID(ctx, id)
}

// RunByID loads one run including its log.
func (s *Store) RunByID(ctx context.Context, id int64) (*Run, error) {
	return scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+`, r.log`+runJoins+` WHERE r.id = ?`, id), true)
}

// ListRuns returns a page of runs, newest first, and the total count.
func (s *Store) ListRuns(ctx context.Context, f RunFilter) ([]*Run, int, error) {
	where := []string{"1 = 1"}
	args := []any{}
	if f.JobID > 0 {
		where = append(where, "r.sync_job_id = ?")
		args = append(args, f.JobID)
	}
	if f.Status != "" && f.Status != "all" {
		where = append(where, "r.status = ?")
		args = append(args, f.Status)
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs r WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+runJoins+` WHERE `+clause+` ORDER BY r.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows, false)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// RecentRuns returns the newest runs for the dashboard.
func (s *Store) RecentRuns(ctx context.Context, limit int) ([]*Run, error) {
	runs, _, err := s.ListRuns(ctx, RunFilter{Limit: limit})
	return runs, err
}

// MarkRunRunning flips a queued run to running.
func (s *Store) MarkRunRunning(ctx context.Context, id int64, command string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ?, started_at = ?, command = ? WHERE id = ?`,
		RunRunning, Now(), command, id)
	return err
}

// RunStats summarises a finished run.
type RunStats struct {
	Status           string
	ExitCode         int
	DurationMS       int64
	FilesTransferred int64
	BytesTransferred int64
	ErrorMessage     string
	Log              string
}

// FinishRun stores the outcome of a run.
func (s *Store) FinishRun(ctx context.Context, id int64, st RunStats) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ?, finished_at = ?, duration_ms = ?, exit_code = ?,
		files_transferred = ?, bytes_transferred = ?, error_message = ?, log = ? WHERE id = ?`,
		st.Status, Now(), st.DurationMS, st.ExitCode, st.FilesTransferred, st.BytesTransferred, st.ErrorMessage, st.Log, id)
	return err
}

// SetRunLog replaces the log of a run (called while it streams).
func (s *Store) SetRunLog(ctx context.Context, id int64, log string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET log = ? WHERE id = ?`, log, id)
	return err
}

// RequestCancel marks a running or queued run as cancelled; the runner picks
// it up and kills the process.
func (s *Store) RequestCancel(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ? WHERE id = ? AND status IN (?, ?)`,
		RunCancelled, id, RunQueued, RunRunning)
	return err
}

// FailQueuedRuns marks runs left behind by a restart as failed.
func (s *Store) FailQueuedRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ?, finished_at = ?, error_message = ?
		WHERE status IN (?, ?)`, RunFailed, Now(), "Interrupted by a restart", RunQueued, RunRunning)
	return err
}

// ActiveRunForJob reports whether a job already has a queued or running run.
func (s *Store) ActiveRunForJob(ctx context.Context, jobID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE sync_job_id = ? AND status IN (?, ?)`,
		jobID, RunQueued, RunRunning).Scan(&n)
	return n > 0, err
}

// RunCounters aggregates the numbers the dashboard shows.
type RunCounters struct {
	Total      int
	Success    int
	Failed     int
	Running    int
	Queued     int
	Last24h    int
	Success24h int
	Failed24h  int
	Bytes24h   int64
	Files24h   int64
	BytesTotal int64
}

// Counters computes the dashboard statistics.
func (s *Store) Counters(ctx context.Context) (*RunCounters, error) {
	var c RunCounters
	dayAgo := FormatTime(time.Now().Add(-24 * time.Hour))
	err := s.db.QueryRowContext(ctx, `SELECT
		COUNT(*),
		COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'queued' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queued_at >= ? THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queued_at >= ? AND status = 'success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queued_at >= ? AND status = 'failed' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queued_at >= ? THEN bytes_transferred ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN queued_at >= ? THEN files_transferred ELSE 0 END), 0),
		COALESCE(SUM(bytes_transferred), 0)
		FROM runs`, dayAgo, dayAgo, dayAgo, dayAgo, dayAgo).Scan(
		&c.Total, &c.Success, &c.Failed, &c.Running, &c.Queued,
		&c.Last24h, &c.Success24h, &c.Failed24h, &c.Bytes24h, &c.Files24h, &c.BytesTotal)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// SuccessRate is the share of successful runs among finished ones, rounded to
// one decimal for display.
func (c RunCounters) SuccessRate() float64 {
	finished := c.Success + c.Failed
	if finished == 0 {
		return 0
	}
	return math.Round(float64(c.Success)/float64(finished)*1000) / 10
}

// DayActivity is one bar of the dashboard activity chart.
type DayActivity struct {
	Day     string
	Success int
	Failed  int
	Bytes   int64
}

// ActivityByDay returns the last n days of run activity, oldest first.
func (s *Store) ActivityByDay(ctx context.Context, days int) ([]DayActivity, error) {
	if days <= 0 {
		days = 14
	}
	since := time.Now().AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)
	rows, err := s.db.QueryContext(ctx, `SELECT substr(queued_at, 1, 10) AS day,
		COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(bytes_transferred), 0)
		FROM runs WHERE queued_at >= ? GROUP BY day ORDER BY day`, FormatTime(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]DayActivity{}
	for rows.Next() {
		var a DayActivity
		if err := rows.Scan(&a.Day, &a.Success, &a.Failed, &a.Bytes); err != nil {
			return nil, err
		}
		found[a.Day] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]DayActivity, 0, days)
	for i := 0; i < days; i++ {
		day := since.AddDate(0, 0, i).Format("2006-01-02")
		a, ok := found[day]
		if !ok {
			a = DayActivity{Day: day}
		}
		out = append(out, a)
	}
	return out, nil
}
