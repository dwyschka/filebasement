// Package engine runs sync jobs: it owns the run queue, executes rsync,
// fires the scheduler and sends the notifications.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dwyschka/filebasement/internal/config"
	"github.com/dwyschka/filebasement/internal/crypt"
	"github.com/dwyschka/filebasement/internal/rsync"
	"github.com/dwyschka/filebasement/internal/store"
	"github.com/robfig/cron/v3"
)

// Engine coordinates runs, schedules and notifications.
type Engine struct {
	Store *store.Store
	Cfg   *config.Config
	Box   *crypt.Box
	Log   *slog.Logger

	queue  chan int64
	notify chan int64

	mu      sync.Mutex
	cancels map[int64]context.CancelFunc
	running map[int64]bool

	http *http.Client

	startOnce sync.Once
	baseCtx   context.Context
}

// New builds an engine around the store and configuration.
func New(st *store.Store, cfg *config.Config, box *crypt.Box, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		Store:   st,
		Cfg:     cfg,
		Box:     box,
		Log:     logger,
		queue:   make(chan int64, 256),
		notify:  make(chan int64, 256),
		cancels: map[int64]context.CancelFunc{},
		running: map[int64]bool{},
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

// Start launches the workers, the scheduler and the notification sender.
func (e *Engine) Start(ctx context.Context) {
	e.startOnce.Do(func() {
		e.baseCtx = ctx

		if err := e.Store.FailQueuedRuns(ctx); err != nil {
			e.Log.Warn("could not clean up interrupted runs", "error", err)
		}

		workers := e.Cfg.MaxConcurrentRuns
		for i := 0; i < workers; i++ {
			go e.worker(ctx)
		}
		go e.notifier(ctx)
		if e.Cfg.SchedulerEnabled {
			go e.scheduler(ctx)
		}
		go e.janitor(ctx)
	})
}

// Trigger queues a run for a job. It returns the queued run.
func (e *Engine) Trigger(ctx context.Context, job *store.SyncJob, trigger string, userID int64, label string, dryRun bool) (*store.Run, error) {
	if !job.Enabled {
		return nil, errors.New("this sync job is disabled")
	}
	if job.SourceType == "remote" && job.DestinationType == "remote" {
		return nil, errors.New("remote to remote transfers are not supported")
	}

	busy, err := e.Store.ActiveRunForJob(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, errors.New("this sync job already has a queued or running run")
	}

	command, err := e.PreviewCommand(job, dryRun)
	if err != nil {
		return nil, err
	}

	run, err := e.Store.CreateRun(ctx, job.ID, 0, trigger, store.RunQueued, dryRun || job.DryRun, userID, label, command.Display)
	if err != nil {
		return nil, err
	}
	if err := e.Store.TouchJobLastRun(ctx, job.ID); err != nil {
		e.Log.Warn("touch job", "error", err)
	}

	select {
	case e.queue <- run.ID:
	default:
		_ = e.Store.FinishRun(ctx, run.ID, store.RunStats{Status: store.RunFailed, ErrorMessage: "the run queue is full"})
		return nil, errors.New("the run queue is full, try again in a moment")
	}

	e.dispatchWebhooks(ctx, job, run, "run.queued")
	return run, nil
}

// TriggerSchedule queues a run on behalf of a schedule.
func (e *Engine) TriggerSchedule(ctx context.Context, job *store.SyncJob, schedule *store.Schedule) (*store.Run, error) {
	run, err := e.Trigger(ctx, job, store.TriggerSchedule, 0, "Schedule: "+schedule.Name, false)
	if err != nil {
		return nil, err
	}
	_, err = e.Store.DB().ExecContext(ctx, `UPDATE runs SET schedule_id = ? WHERE id = ?`, schedule.ID, run.ID)
	if err != nil {
		e.Log.Warn("link run to schedule", "error", err)
	}
	if err := e.Store.TouchSchedule(ctx, schedule.ID); err != nil {
		e.Log.Warn("touch schedule", "error", err)
	}
	run.ScheduleID = schedule.ID
	return run, nil
}

// Cancel stops a queued or running run.
func (e *Engine) Cancel(ctx context.Context, runID int64) error {
	e.mu.Lock()
	cancel, ok := e.cancels[runID]
	e.mu.Unlock()
	if ok {
		cancel()
	}
	return e.Store.RequestCancel(ctx, runID)
}

// IsRunning reports whether the engine currently executes a run.
func (e *Engine) IsRunning(runID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running[runID]
}

func (e *Engine) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case runID := <-e.queue:
			e.execute(ctx, runID)
		}
	}
}

// execute runs one queued run to completion.
func (e *Engine) execute(ctx context.Context, runID int64) {
	run, err := e.Store.RunByID(ctx, runID)
	if err != nil {
		e.Log.Error("load run", "run", runID, "error", err)
		return
	}
	if run.Status == store.RunCancelled {
		return
	}

	job, err := e.Store.SyncJobByID(ctx, run.SyncJobID)
	if err != nil {
		_ = e.Store.FinishRun(ctx, runID, store.RunStats{Status: store.RunFailed, ErrorMessage: "the sync job no longer exists"})
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.cancels[runID] = cancel
	e.running[runID] = true
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.cancels, runID)
		delete(e.running, runID)
		e.mu.Unlock()
	}()

	cmd, cleanup, err := e.BuildCommand(job, run.DryRun)
	if err != nil {
		e.finish(ctx, job, run, store.RunStats{Status: store.RunFailed, ErrorMessage: err.Error()})
		return
	}
	defer cleanup()

	if err := e.Store.MarkRunRunning(ctx, runID, cmd.Display); err != nil {
		e.Log.Error("mark run running", "run", runID, "error", err)
	}
	e.dispatchWebhooks(ctx, job, run, "run.started")

	e.Log.Info("starting run", "run", runID, "job", job.Name, "command", cmd.Display)

	buf := rsync.NewLogBuffer(e.Cfg.RunLogLimit)
	flushDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		defer close(flushDone)
		for {
			select {
			case <-runCtx.Done():
				_ = e.Store.SetRunLog(context.WithoutCancel(ctx), runID, buf.String())
				return
			case <-ticker.C:
				_ = e.Store.SetRunLog(context.WithoutCancel(ctx), runID, buf.String())
			}
		}
	}()

	exitCode, elapsed, runErr := rsync.Run(runCtx, e.Cfg.RsyncBin, cmd, buf)
	cancel()
	<-flushDone

	output := buf.String()
	stats := rsync.ParseStats(output)

	result := store.RunStats{
		Status:           store.RunSuccess,
		ExitCode:         exitCode,
		DurationMS:       elapsed.Milliseconds(),
		FilesTransferred: stats.FilesTransferred,
		BytesTransferred: stats.BytesTransferred,
		Log:              output,
	}
	switch {
	case ctx.Err() != nil:
		result.Status = store.RunCancelled
		result.ErrorMessage = "interrupted by shutdown"
	case runErr != nil && strings.Contains(runErr.Error(), "cancelled"):
		result.Status = store.RunCancelled
		result.ErrorMessage = "cancelled by the user"
	case runErr != nil:
		result.Status = store.RunFailed
		result.ErrorMessage = runErr.Error()
		if tail := lastLines(output, 6); tail != "" {
			result.ErrorMessage += ": " + tail
		}
	}

	// Post-sync hook: a shell script the job asks for after this outcome.
	// A cancelled run is final, so the hook never runs for it.
	if result.Status != store.RunCancelled &&
		strings.TrimSpace(job.PostScript) != "" &&
		shouldRunPostScript(job.PostScriptWhen, result.Status) {
		_ = e.Store.SetRunLog(context.WithoutCancel(ctx), runID,
			strings.TrimRight(output, "\n")+"\n--- post-sync script running ---\n")
		hook := e.RunPostScript(ctx, job, run, result.Status, result)
		if hook.Ran {
			output = strings.TrimRight(output, "\n") + "\n" + postScriptLog(hook)
			result.Log = output
			if hook.Err != nil {
				if result.ErrorMessage != "" {
					result.ErrorMessage += "; " + hook.Err.Error()
				} else {
					result.ErrorMessage = hook.Err.Error()
				}
				result.Status = store.RunFailed
			}
			e.Log.Info("post-sync script", "run", runID, "job", job.Name,
				"exit", hook.ExitCode, "timed_out", hook.TimedOut, "ms", hook.Duration.Milliseconds())
		}
	}

	if err := e.Store.FinishRun(context.WithoutCancel(ctx), runID, result); err != nil {
		e.Log.Error("finish run", "run", runID, "error", err)
	}
	e.writeRunLogFile(runID, output)

	e.Log.Info("run finished", "run", runID, "job", job.Name, "status", result.Status,
		"files", result.FilesTransferred, "bytes", result.BytesTransferred, "duration_ms", result.DurationMS)

	select {
	case e.notify <- runID:
	default:
		e.Log.Warn("notification queue full", "run", runID)
	}
}

func (e *Engine) finish(ctx context.Context, job *store.SyncJob, run *store.Run, st store.RunStats) {
	if err := e.Store.FinishRun(ctx, run.ID, st); err != nil {
		e.Log.Error("finish run", "run", run.ID, "error", err)
	}
	select {
	case e.notify <- run.ID:
	default:
	}
}

// writeRunLogFile keeps a copy of the output next to the database.
func (e *Engine) writeRunLogFile(runID int64, output string) {
	path := filepath.Join(e.Cfg.LogDir, fmt.Sprintf("run-%d.log", runID))
	if err := os.WriteFile(path, []byte(output), 0o640); err != nil {
		e.Log.Warn("write run log", "path", path, "error", err)
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	out := strings.Join(kept, " | ")
	if len(out) > 500 {
		out = out[:500] + "…"
	}
	return out
}

// PreviewCommand renders the command a run would execute without touching the
// stored credentials, so the UI can always show it.
func (e *Engine) PreviewCommand(job *store.SyncJob, dryRun bool) (rsync.Command, error) {
	cmd, cleanup, err := e.buildCommand(job, dryRun || job.DryRun, true)
	cleanup()
	return cmd, err
}

// BuildCommand assembles the rsync invocation for a job, writing the ssh key
// to disk when one is needed. The returned cleanup removes that key.
func (e *Engine) BuildCommand(job *store.SyncJob, dryRun bool) (rsync.Command, func(), error) {
	return e.buildCommand(job, dryRun, false)
}

func (e *Engine) buildCommand(job *store.SyncJob, dryRun, preview bool) (rsync.Command, func(), error) {
	noop := func() {}

	opts := rsync.Options{
		Archive:     job.Archive,
		DeleteExtra: job.DeleteExtra,
		Compress:    job.Compress,
		Checksum:    job.Checksum,
		DryRun:      dryRun || job.DryRun,
		BandwidthKB: job.BandwidthLimitKB,
		Excludes:    splitLines(job.ExcludePatterns),
		ExtraArgs:   splitFields(job.ExtraArgs),
	}

	source := job.SourcePath
	destination := job.DestinationPath
	var sshShell []string
	var env []string
	var cleanups []func()
	fail := func(err error) (rsync.Command, func(), error) {
		for _, fn := range cleanups {
			fn()
		}
		return rsync.Command{}, noop, err
	}

	switch {
	case job.SourceType == "remote" && job.DestinationType == "remote":
		return fail(errors.New("remote to remote transfers are not supported"))
	case job.SourceType == "remote":
		remote, err := e.Store.RemoteByID(context.Background(), job.SourceRemoteID)
		if err != nil {
			return fail(errors.New("the source remote no longer exists"))
		}
		shell, extraEnv, cleanup, err := e.sshCommand(remote, preview)
		if err != nil {
			return fail(err)
		}
		cleanups = append(cleanups, cleanup)
		sshShell, env = shell, extraEnv
		source = remote.Username + "@" + remote.Host + ":" + job.SourcePath
	case job.DestinationType == "remote":
		remote, err := e.Store.RemoteByID(context.Background(), job.DestinationRemoteID)
		if err != nil {
			return fail(errors.New("the destination remote no longer exists"))
		}
		shell, extraEnv, cleanup, err := e.sshCommand(remote, preview)
		if err != nil {
			return fail(err)
		}
		cleanups = append(cleanups, cleanup)
		sshShell, env = shell, extraEnv
		destination = remote.Username + "@" + remote.Host + ":" + job.DestinationPath
	}

	args := rsync.TargetArgs(source, destination, opts, sshShell)
	cmd := rsync.Command{Args: args, Env: env, Display: rsync.Render(args)}
	return cmd, func() {
		for _, fn := range cleanups {
			fn()
		}
	}, nil
}

var safeName = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// sshCommand builds the ssh prefix used by rsync for one remote. In preview
// mode nothing is decrypted or written; the key path is only rendered.
func (e *Engine) sshCommand(remote *store.Remote, preview bool) ([]string, []string, func(), error) {
	noop := func() {}
	knownHosts := filepath.Join(e.Cfg.DataDir, "known_hosts")
	parts := []string{"ssh",
		"-p", fmt.Sprintf("%d", remote.Port),
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + knownHosts,
		"-o", "ConnectTimeout=20",
	}
	env := []string{}

	keyPath := filepath.Join(e.Cfg.DataDir, "keys", "remote-"+safeName.ReplaceAllString(remote.Name, "_")+"-"+fmt.Sprint(remote.ID)+".key")

	switch remote.AuthType {
	case "password":
		parts = append([]string{e.Cfg.SshpassBin, "-e"}, parts...)
		if preview {
			env = append(env, "SSHPASS=••••••")
			break
		}
		password, err := e.Box.Open(remote.Password)
		if err != nil {
			return nil, nil, noop, errors.New("the stored password cannot be decrypted, re-enter it on the remote")
		}
		if password == "" {
			return nil, nil, noop, errors.New("this remote uses password authentication but no password is stored")
		}
		env = append(env, "SSHPASS="+password)
	case "agent":
		// Rely on the ambient SSH agent; nothing to add.
	default:
		if preview {
			parts = append(parts, "-i", keyPath)
			break
		}
		key, err := e.Box.Open(remote.PrivateKey)
		if err != nil {
			return nil, nil, noop, errors.New("the stored SSH key cannot be decrypted, re-enter it on the remote")
		}
		if strings.TrimSpace(key) == "" {
			return nil, nil, noop, errors.New("this remote uses key authentication but no key is stored")
		}
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
			return nil, nil, noop, err
		}
		if err := os.WriteFile(keyPath, []byte(normalizeKey(key)), 0o600); err != nil {
			return nil, nil, noop, err
		}
		parts = append(parts, "-i", keyPath)
	}

	return parts, env, noop, nil
}

// normalizeKey makes a pasted key readable by ssh: one trailing newline.
func normalizeKey(key string) string {
	key = strings.ReplaceAll(key, "\r\n", "\n")
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	return key + "\n"
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func splitFields(s string) []string { return strings.Fields(s) }

// ValidateCron checks a cron expression with the standard 5-field parser.
func ValidateCron(expr string) error {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	_, err := parser.Parse(strings.TrimSpace(expr))
	if err != nil {
		return fmt.Errorf("invalid cron expression: %w", err)
	}
	return nil
}

// NextRun returns the next fire time of a cron expression.
func NextRun(expr string, from time.Time) (time.Time, error) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sch, err := parser.Parse(strings.TrimSpace(expr))
	if err != nil {
		return time.Time{}, err
	}
	return sch.Next(from), nil
}

// DescribeCron renders a short human description of a cron expression.
func DescribeCron(expr string) string {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return ""
	}
	if expr == "0 * * * *" {
		return "Every hour"
	}
	if expr == "* * * * *" {
		return "Every minute"
	}
	minute, hour, dom, month, dow := fields[0], fields[1], fields[2], fields[3], fields[4]
	if dom == "*" && month == "*" && dow == "*" {
		if strings.HasPrefix(minute, "*/") && hour == "*" {
			return "Every " + strings.TrimPrefix(minute, "*/") + " minutes"
		}
		if hour == "*" {
			return "Hourly at minute " + minute
		}
		if isNumber(minute) && isNumber(hour) {
			return fmt.Sprintf("Daily at %02s:%02s", pad(hour), pad(minute))
		}
		if isNumber(minute) && strings.HasPrefix(hour, "*/") {
			return "Every " + strings.TrimPrefix(hour, "*/") + " hours"
		}
	}
	if isNumber(minute) && isNumber(hour) && dom == "*" && month == "*" && dow != "*" {
		return fmt.Sprintf("%s at %02s:%02s", weekdayName(dow), pad(hour), pad(minute))
	}
	return ""
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func pad(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func weekdayName(s string) string {
	names := map[string]string{"0": "Sundays", "1": "Mondays", "2": "Tuesdays", "3": "Wednesdays",
		"4": "Thursdays", "5": "Fridays", "6": "Saturdays", "7": "Sundays"}
	if n, ok := names[s]; ok {
		return n
	}
	return "Every " + s
}
