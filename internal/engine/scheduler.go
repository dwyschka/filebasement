package engine

import (
	"context"
	"time"

	"github.com/filebasement/filebasement/internal/store"
)

// scheduler fires the cron schedules. It wakes up every 20 seconds and asks
// each active schedule whether it is due, comparing with the last time it ran
// so a restart never re-fires a run.
func (e *Engine) scheduler(ctx context.Context) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	lastFired := map[int64]time.Time{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		schedules, err := e.Store.ActiveSchedules(ctx)
		if err != nil {
			e.Log.Error("load schedules", "error", err)
			continue
		}

		now := time.Now()
		for _, sc := range schedules {
			reference := sc.LastRunAt
			if mem, ok := lastFired[sc.ID]; ok && mem.After(reference) {
				reference = mem
			}
			if reference.IsZero() {
				reference = sc.CreatedAt
			}
			if reference.IsZero() {
				reference = now.Add(-time.Minute)
			}

			next, err := NextRun(sc.Cron, reference)
			if err != nil {
				e.Log.Warn("invalid schedule expression", "schedule", sc.ID, "cron", sc.Cron, "error", err)
				continue
			}
			if next.After(now) {
				continue
			}

			lastFired[sc.ID] = now

			job, err := e.Store.SyncJobByID(ctx, sc.SyncJobID)
			if err != nil {
				e.Log.Warn("schedule job missing", "schedule", sc.ID, "error", err)
				continue
			}
			if !job.Enabled {
				continue
			}

			run, err := e.TriggerSchedule(ctx, job, sc)
			if err != nil {
				e.Log.Info("schedule skipped", "schedule", sc.ID, "job", job.Name, "reason", err)
				e.Audit(ctx, &store.AuditEntry{
					Actor:      "scheduler",
					Action:     "run.skipped",
					EntityType: "sync_job",
					EntityID:   itoa(job.ID),
					Summary:    "Scheduled run skipped for " + job.Name + ": " + err.Error(),
				})
				continue
			}
			e.Audit(ctx, &store.AuditEntry{
				Actor:      "scheduler",
				Action:     "run.trigger",
				EntityType: "sync_job",
				EntityID:   itoa(job.ID),
				Summary:    "Schedule \"" + sc.Name + "\" started run #" + itoa(run.ID) + " of " + job.Name,
			})
		}
	}
}

// janitor cleans expired sessions and old log files.
func (e *Engine) janitor(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := e.Store.PurgeExpiredSessions(ctx); err != nil {
				e.Log.Warn("purge sessions", "error", err)
			}
		}
	}
}

// Audit writes an activity log entry, never failing the caller.
func (e *Engine) Audit(ctx context.Context, entry *store.AuditEntry) {
	entry.CreatedAt = time.Now()
	if err := e.Store.Audit(ctx, entry); err != nil {
		e.Log.Warn("audit", "error", err)
	}
}

func itoa(n int64) string {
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
