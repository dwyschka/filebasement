package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/dwyschka/filebasement/internal/crypt"
)

// SyncJob is a preconfigured rsync transfer between two locations.
type SyncJob struct {
	ID                    int64
	Name                  string
	Description           string
	SourceType            string // local | remote
	SourceRemoteID        int64
	SourcePath            string
	DestinationType       string
	DestinationRemoteID   int64
	DestinationPath       string
	Enabled               bool
	DryRun                bool
	Archive               bool
	DeleteExtra           bool
	Compress              bool
	Checksum              bool
	BandwidthLimitKB      int
	ExcludePatterns       string
	ExtraArgs             string
	NotificationTrigger   string // always | failure | never
	NotificationSelection string // all | selected
	// PostScript is a shell script executed after the transfer, when
	// PostScriptWhen matches the outcome of the run.
	PostScript     string
	PostScriptWhen string // success | always | failure
	WebhookToken   string
	LastRunAt      time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	CreatedBy      int64
	CreatedByName  string

	// Joined / derived, filled by the store.
	SourceRemoteName      string
	DestinationRemoteName string
	SchedulesCount        int
	ChannelsCount         int
	LastRunStatus         string
	Channels              []*NotificationChannel
}

// SourceLabel is the human readable source, e.g. "vps:/var/www".
func (j *SyncJob) SourceLabel() string {
	if j.SourceType == "remote" {
		name := j.SourceRemoteName
		if name == "" {
			name = "deleted remote"
		}
		return name + ":" + j.SourcePath
	}
	return j.SourcePath
}

// DestinationLabel is the human readable destination.
func (j *SyncJob) DestinationLabel() string {
	if j.DestinationType == "remote" {
		name := j.DestinationRemoteName
		if name == "" {
			name = "deleted remote"
		}
		return name + ":" + j.DestinationPath
	}
	return j.DestinationPath
}

// ModeLabel summarises the transfer direction for badges.
func (j *SyncJob) ModeLabel() string {
	switch {
	case j.SourceType == "remote" && j.DestinationType == "remote":
		return "remote → remote"
	case j.SourceType == "remote":
		return "pull"
	case j.DestinationType == "remote":
		return "push"
	default:
		return "local"
	}
}

const syncJobColumns = `j.id, j.name, j.description, j.source_type, COALESCE(j.source_remote_id, 0), j.source_path,
	j.destination_type, COALESCE(j.destination_remote_id, 0), j.destination_path,
	j.enabled, j.dry_run, j.archive, j.delete_extra, j.compress, j.checksum, j.bandwidth_limit_kb,
	j.exclude_patterns, j.extra_args, j.notification_trigger, j.notification_selection, j.webhook_token,
	j.post_script, j.post_script_when,
	COALESCE(j.last_run_at, ''), j.created_at, j.updated_at, COALESCE(j.created_by, 0), COALESCE(u.name, ''),
	COALESCE(sr.name, ''), COALESCE(dr.name, ''),
	(SELECT COUNT(*) FROM schedules sc WHERE sc.sync_job_id = j.id),
	(SELECT COUNT(*) FROM sync_job_channels jc WHERE jc.sync_job_id = j.id),
	COALESCE((SELECT r.status FROM runs r WHERE r.sync_job_id = j.id ORDER BY r.id DESC LIMIT 1), '')`

const syncJobJoins = ` FROM sync_jobs j
	LEFT JOIN users u ON u.id = j.created_by
	LEFT JOIN remotes sr ON sr.id = j.source_remote_id
	LEFT JOIN remotes dr ON dr.id = j.destination_remote_id`

func scanSyncJob(row interface{ Scan(...any) error }) (*SyncJob, error) {
	var j SyncJob
	var enabled, dry, archive, del, compress, checksum int
	var lastRun, created, updated string
	err := row.Scan(&j.ID, &j.Name, &j.Description, &j.SourceType, &j.SourceRemoteID, &j.SourcePath,
		&j.DestinationType, &j.DestinationRemoteID, &j.DestinationPath,
		&enabled, &dry, &archive, &del, &compress, &checksum, &j.BandwidthLimitKB,
		&j.ExcludePatterns, &j.ExtraArgs, &j.NotificationTrigger, &j.NotificationSelection, &j.WebhookToken,
		&j.PostScript, &j.PostScriptWhen,
		&lastRun, &created, &updated, &j.CreatedBy, &j.CreatedByName,
		&j.SourceRemoteName, &j.DestinationRemoteName, &j.SchedulesCount, &j.ChannelsCount, &j.LastRunStatus)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	j.Enabled = enabled == 1
	j.DryRun = dry == 1
	j.Archive = archive == 1
	j.DeleteExtra = del == 1
	j.Compress = compress == 1
	j.Checksum = checksum == 1
	j.LastRunAt = ParseTime(lastRun)
	j.CreatedAt = ParseTime(created)
	j.UpdatedAt = ParseTime(updated)
	return &j, nil
}

// JobFilter narrows the sync job list.
type JobFilter struct {
	Search string
	State  string // all | enabled | disabled | failing
}

// ListSyncJobs returns the jobs matching the filter.
func (s *Store) ListSyncJobs(ctx context.Context, f JobFilter) ([]*SyncJob, error) {
	where := []string{"1 = 1"}
	args := []any{}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, "(j.name LIKE ? OR j.source_path LIKE ? OR j.destination_path LIKE ? OR j.description LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like, like)
	}
	switch f.State {
	case "enabled":
		where = append(where, "j.enabled = 1")
	case "disabled":
		where = append(where, "j.enabled = 0")
	case "failing":
		where = append(where, "j.enabled = 1 AND COALESCE((SELECT r.status FROM runs r WHERE r.sync_job_id = j.id ORDER BY r.id DESC LIMIT 1), '') = 'failed'")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+syncJobColumns+syncJobJoins+` WHERE `+strings.Join(where, " AND ")+` ORDER BY j.name COLLATE NOCASE`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SyncJob
	for rows.Next() {
		j, err := scanSyncJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SyncJobByID loads one job with its notification channels.
func (s *Store) SyncJobByID(ctx context.Context, id int64) (*SyncJob, error) {
	j, err := scanSyncJob(s.db.QueryRowContext(ctx, `SELECT `+syncJobColumns+syncJobJoins+` WHERE j.id = ?`, id))
	if err != nil {
		return nil, err
	}
	j.Channels, err = s.ChannelsForJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return j, nil
}

// SyncJobByWebhookToken resolves the incoming webhook token of a job.
func (s *Store) SyncJobByWebhookToken(ctx context.Context, token string) (*SyncJob, error) {
	return scanSyncJob(s.db.QueryRowContext(ctx, `SELECT `+syncJobColumns+syncJobJoins+` WHERE j.webhook_token = ?`, token))
}

// SyncJobInput carries the editable fields of a sync job.
type SyncJobInput struct {
	Name                  string
	Description           string
	SourceType            string
	SourceRemoteID        int64
	SourcePath            string
	DestinationType       string
	DestinationRemoteID   int64
	DestinationPath       string
	Enabled               bool
	DryRun                bool
	Archive               bool
	DeleteExtra           bool
	Compress              bool
	Checksum              bool
	BandwidthLimitKB      int
	ExcludePatterns       string
	ExtraArgs             string
	NotificationTrigger   string
	NotificationSelection string
	PostScript            string
	PostScriptWhen        string
	ChannelIDs            []int64
	CreatedBy             int64
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CreateSyncJob inserts a job and its channel selection.
func (s *Store) CreateSyncJob(ctx context.Context, in SyncJobInput) (*SyncJob, error) {
	now := Now()
	var id int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO sync_jobs
			(name, description, source_type, source_remote_id, source_path, destination_type, destination_remote_id, destination_path,
			 enabled, dry_run, archive, delete_extra, compress, checksum, bandwidth_limit_kb, exclude_patterns, extra_args,
			 notification_trigger, notification_selection, webhook_token,
			 post_script, post_script_when, created_at, updated_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), in.SourceType,
			nullInt(in.SourceRemoteID), strings.TrimSpace(in.SourcePath), in.DestinationType,
			nullInt(in.DestinationRemoteID), strings.TrimSpace(in.DestinationPath),
			bit(in.Enabled), bit(in.DryRun), bit(in.Archive), bit(in.DeleteExtra), bit(in.Compress), bit(in.Checksum),
			in.BandwidthLimitKB, strings.TrimSpace(in.ExcludePatterns), strings.TrimSpace(in.ExtraArgs),
			in.NotificationTrigger, in.NotificationSelection, cryptToken(),
			in.PostScript, in.PostScriptWhen, now, now, nullInt(in.CreatedBy))
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return s.setJobChannels(ctx, tx, id, in.ChannelIDs)
	})
	if err != nil {
		return nil, err
	}
	return s.SyncJobByID(ctx, id)
}

// UpdateSyncJob writes a job and its channel selection.
func (s *Store) UpdateSyncJob(ctx context.Context, id int64, in SyncJobInput) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE sync_jobs SET
			name = ?, description = ?, source_type = ?, source_remote_id = ?, source_path = ?,
			destination_type = ?, destination_remote_id = ?, destination_path = ?,
			enabled = ?, dry_run = ?, archive = ?, delete_extra = ?, compress = ?, checksum = ?,
			bandwidth_limit_kb = ?, exclude_patterns = ?, extra_args = ?,
			notification_trigger = ?, notification_selection = ?,
			post_script = ?, post_script_when = ?, updated_at = ?
			WHERE id = ?`,
			strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), in.SourceType,
			nullInt(in.SourceRemoteID), strings.TrimSpace(in.SourcePath), in.DestinationType,
			nullInt(in.DestinationRemoteID), strings.TrimSpace(in.DestinationPath),
			bit(in.Enabled), bit(in.DryRun), bit(in.Archive), bit(in.DeleteExtra), bit(in.Compress), bit(in.Checksum),
			in.BandwidthLimitKB, strings.TrimSpace(in.ExcludePatterns), strings.TrimSpace(in.ExtraArgs),
			in.NotificationTrigger, in.NotificationSelection,
			in.PostScript, in.PostScriptWhen, Now(), id)
		if err != nil {
			return err
		}
		return s.setJobChannels(ctx, tx, id, in.ChannelIDs)
	})
}

func (s *Store) setJobChannels(ctx context.Context, tx *sql.Tx, jobID int64, ids []int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_job_channels WHERE sync_job_id = ?`, jobID); err != nil {
		return err
	}
	for _, channelID := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO sync_job_channels (sync_job_id, channel_id) VALUES (?, ?)`, jobID, channelID); err != nil {
			return err
		}
	}
	return nil
}

// SetSyncJobEnabled toggles the master switch of a job.
func (s *Store) SetSyncJobEnabled(ctx context.Context, id int64, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sync_jobs SET enabled = ?, updated_at = ? WHERE id = ?`, bit(enabled), Now(), id)
	return err
}

// RegenerateWebhookToken rotates the incoming webhook token.
func (s *Store) RegenerateWebhookToken(ctx context.Context, id int64) (string, error) {
	token := cryptToken()
	_, err := s.db.ExecContext(ctx, `UPDATE sync_jobs SET webhook_token = ?, updated_at = ? WHERE id = ?`, token, Now(), id)
	return token, err
}

// DeleteSyncJob removes a job with its schedules, runs and log files.
func (s *Store) DeleteSyncJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_jobs WHERE id = ?`, id)
	return err
}

// TouchJobLastRun records when a run started for the index column.
func (s *Store) TouchJobLastRun(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sync_jobs SET last_run_at = ? WHERE id = ?`, Now(), id)
	return err
}

// EnabledJobs returns the jobs the scheduler may fire.
func (s *Store) EnabledJobs(ctx context.Context) ([]*SyncJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+syncJobColumns+syncJobJoins+` WHERE j.enabled = 1 ORDER BY j.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SyncJob
	for rows.Next() {
		j, err := scanSyncJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CountSyncJobs reports how many jobs exist.
func (s *Store) CountSyncJobs(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_jobs`).Scan(&n)
	return n, err
}

// CountEnabledJobs reports how many jobs are switched on.
func (s *Store) CountEnabledJobs(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_jobs WHERE enabled = 1`).Scan(&n)
	return n, err
}

// cryptToken produces an unguessable webhook token.
func cryptToken() string { return crypt.RandomToken(24) }
