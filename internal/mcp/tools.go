package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dwyschka/filebasement/internal/engine"
	"github.com/dwyschka/filebasement/internal/store"
)

// tool is one MCP tool: its descriptor plus the function behind it.
type tool struct {
	name        string
	description string
	schema      map[string]any
	// write tools change state and therefore need an operator or admin.
	write bool
	run   func(ctx context.Context, user *store.User, args map[string]any) (any, string, error)
}

func (s *Server) registerTools() {
	s.once.Do(func() {
		s.tools = []*tool{
			s.listSyncJobsTool(),
			s.getSyncJobTool(),
			s.triggerSyncTool(),
			s.listRunsTool(),
			s.getRunTool(),
			s.cancelRunTool(),
			s.listRemotesTool(),
			s.overviewTool(),
		}
	})
}

// toolDescriptors renders the tools/list payload.
func (s *Server) toolDescriptors() []map[string]any {
	out := make([]map[string]any, 0, len(s.tools))
	for _, t := range s.tools {
		out = append(out, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.schema,
		})
	}
	return out
}

func (s *Server) toolByName(name string) *tool {
	for _, t := range s.tools {
		if t.name == name {
			return t
		}
	}
	return nil
}

func (s *Server) callTool(ctx context.Context, user *store.User, req *rpcRequest) *rpcResponse {
	if len(req.ID) == 0 {
		return nil
	}

	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: codeInvalidParams, Message: "invalid params"}}
	}

	t := s.toolByName(params.Name)
	if t == nil {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{
			Code:    codeInvalidParams,
			Message: fmt.Sprintf("unknown tool %q", params.Name),
		}}
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}

	if t.write && !user.Role.CanWrite() {
		return toolResult(req.ID, nil, "Permission denied: this token's account has the viewer role and cannot change anything.", true)
	}

	payload, text, err := t.run(ctx, user, params.Arguments)
	if err != nil {
		return toolResult(req.ID, payload, asToolError(err), true)
	}
	return toolResult(req.ID, payload, text, false)
}

func toolResult(id json.RawMessage, payload any, text string, isError bool) *rpcResponse {
	return &rpcResponse{JSONRPC: "2.0", ID: id, Result: callToolResult{
		Content:           []contentBlock{{Type: "text", Text: text}},
		StructuredContent: payload,
		IsError:           isError,
	}}
}

// --- argument helpers ------------------------------------------------------

func argString(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func argInt(args map[string]any, key string, fallback int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err == nil {
			return n
		}
	}
	return fallback
}

func argBool(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case float64:
		return v != 0
	}
	return false
}

func object(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	} else {
		schema["additionalProperties"] = false
	}
	return schema
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func enumProp(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": description, "enum": values}
}

// --- payload types ---------------------------------------------------------

type jobView struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Enabled       bool   `json:"enabled"`
	DryRun        bool   `json:"dry_run"`
	Mode          string `json:"mode"`
	Source        string `json:"source"`
	Destination   string `json:"destination"`
	BandwidthKB   int    `json:"bandwidth_limit_kb,omitempty"`
	DeleteExtra   bool   `json:"delete_extra"`
	Checksum      bool   `json:"checksum"`
	Schedules     int    `json:"schedules"`
	LastRunAt     string `json:"last_run_at,omitempty"`
	LastRunStatus string `json:"last_run_status,omitempty"`
	Webhook       string `json:"webhook_path"`
	Notify        string `json:"notify"`
	// PostScriptWhen is set when the job runs a shell script after the
	// transfer; the script itself is only shown by get_sync_job.
	PostScriptWhen string `json:"post_script_when,omitempty"`
}

type runView struct {
	ID           int64  `json:"id"`
	JobID        int64  `json:"job_id"`
	Job          string `json:"job"`
	Status       string `json:"status"`
	Trigger      string `json:"trigger"`
	TriggeredBy  string `json:"triggered_by,omitempty"`
	DryRun       bool   `json:"dry_run"`
	QueuedAt     string `json:"queued_at"`
	StartedAt    string `json:"started_at,omitempty"`
	FinishedAt   string `json:"finished_at,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	Files        int64  `json:"files_transferred"`
	Bytes        int64  `json:"bytes_transferred"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	Error        string `json:"error,omitempty"`
	LogAvailable bool   `json:"log_available"`
}

type scheduleView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Cron      string `json:"cron"`
	Enabled   bool   `json:"enabled"`
	NextRun   string `json:"next_run,omitempty"`
	LastRunAt string `json:"last_run_at,omitempty"`
}

func toJobView(job *store.SyncJob) jobView {
	view := jobView{
		ID:            job.ID,
		Name:          job.Name,
		Description:   job.Description,
		Enabled:       job.Enabled,
		DryRun:        job.DryRun,
		Mode:          job.ModeLabel(),
		Source:        job.SourceLabel(),
		Destination:   job.DestinationLabel(),
		BandwidthKB:   job.BandwidthLimitKB,
		DeleteExtra:   job.DeleteExtra,
		Checksum:      job.Checksum,
		Schedules:     job.SchedulesCount,
		LastRunStatus: job.LastRunStatus,
		Webhook:       "/api/webhooks/" + job.WebhookToken,
		Notify:        job.NotificationTrigger,
	}
	if strings.TrimSpace(job.PostScript) != "" {
		view.PostScriptWhen = job.PostScriptWhen
	}
	if !job.LastRunAt.IsZero() {
		view.LastRunAt = store.FormatTime(job.LastRunAt)
	}
	return view
}

func toRunView(run *store.Run) runView {
	return runView{
		ID:           run.ID,
		JobID:        run.SyncJobID,
		Job:          run.JobName,
		Status:       run.Status,
		Trigger:      run.Trigger,
		TriggeredBy:  run.TriggeredByLabel,
		DryRun:       run.DryRun,
		QueuedAt:     store.FormatTime(run.QueuedAt),
		StartedAt:    store.FormatTime(run.StartedAt),
		FinishedAt:   store.FormatTime(run.FinishedAt),
		DurationMS:   run.DurationMS,
		Files:        run.FilesTransferred,
		Bytes:        run.BytesTransferred,
		ExitCode:     run.ExitCode,
		Error:        run.ErrorMessage,
		LogAvailable: run.Log != "",
	}
}

// --- tools -----------------------------------------------------------------

func (s *Server) listSyncJobsTool() *tool {
	return &tool{
		name:        "list_sync_jobs",
		description: "List the configured rsync sync jobs with their source, destination, state and last run. Optionally filter by a search term or by state (all, enabled, disabled, failing).",
		write:       false,
		schema: object(map[string]any{
			"search": prop("string", "Match the job name, description or path"),
			"state":  enumProp("Only jobs in this state", "all", "enabled", "disabled", "failing"),
		}),
		run: func(ctx context.Context, _ *store.User, args map[string]any) (any, string, error) {
			state := argString(args, "state")
			if state == "" {
				state = "all"
			}
			jobs, err := s.Store.ListSyncJobs(ctx, store.JobFilter{Search: argString(args, "search"), State: state})
			if err != nil {
				return nil, "", err
			}
			views := make([]jobView, 0, len(jobs))
			var b strings.Builder
			fmt.Fprintf(&b, "%d sync job(s):\n", len(jobs))
			for _, job := range jobs {
				views = append(views, toJobView(job))
				status := "never run"
				if job.LastRunStatus != "" {
					status = job.LastRunStatus
				}
				stateLabel := "paused"
				if job.Enabled {
					stateLabel = "enabled"
				}
				fmt.Fprintf(&b, "- #%d %s (%s, %s): %s -> %s, last run %s\n",
					job.ID, job.Name, stateLabel, job.ModeLabel(), job.SourceLabel(), job.DestinationLabel(), status)
			}
			if len(jobs) == 0 {
				b.WriteString("No sync job matches; create one in the web interface first.\n")
			}
			return map[string]any{"jobs": views, "count": len(views)}, b.String(), nil
		},
	}
}

func (s *Server) getSyncJobTool() *tool {
	return &tool{
		name:        "get_sync_job",
		description: "Read one sync job in detail: options, notification policy, webhook path, its cron schedules and the last few runs.",
		write:       false,
		schema: object(map[string]any{
			"job_id": prop("integer", "The sync job id"),
		}, "job_id"),
		run: func(ctx context.Context, _ *store.User, args map[string]any) (any, string, error) {
			jobID := argInt(args, "job_id", 0)
			if jobID <= 0 {
				return nil, "", toolError("job_id is required")
			}
			job, err := s.Store.SyncJobByID(ctx, int64(jobID))
			if err != nil {
				return nil, "", toolError("sync job %d does not exist", jobID)
			}
			schedules, err := s.Store.SchedulesForJob(ctx, job.ID)
			if err != nil {
				return nil, "", err
			}
			runs, _, err := s.Store.ListRuns(ctx, store.RunFilter{JobID: job.ID, Limit: 5})
			if err != nil {
				return nil, "", err
			}

			scheduleViews := make([]scheduleView, 0, len(schedules))
			for _, sc := range schedules {
				view := scheduleView{ID: sc.ID, Name: sc.Name, Cron: sc.Cron, Enabled: sc.Enabled}
				if next, err := nextRun(sc.Cron, sc); err == nil {
					view.NextRun = store.FormatTime(next)
				}
				if !sc.LastRunAt.IsZero() {
					view.LastRunAt = store.FormatTime(sc.LastRunAt)
				}
				scheduleViews = append(scheduleViews, view)
			}
			runViews := make([]runView, 0, len(runs))
			var b strings.Builder
			view := toJobView(job)
			fmt.Fprintf(&b, "#%d %s — %s\n", job.ID, job.Name, map[bool]string{true: "enabled", false: "paused"}[job.Enabled])
			fmt.Fprintf(&b, "Source: %s\nDestination: %s\n", job.SourceLabel(), job.DestinationLabel())
			fmt.Fprintf(&b, "Options: archive=%t compress=%t checksum=%t delete=%t dry_run=%t bandwidth=%d KiB/s\n",
				job.Archive, job.Compress, job.Checksum, job.DeleteExtra, job.DryRun, job.BandwidthLimitKB)
			if job.ExcludePatterns != "" {
				fmt.Fprintf(&b, "Excludes: %s\n", strings.ReplaceAll(job.ExcludePatterns, "\n", ", "))
			}
			fmt.Fprintf(&b, "Notifications: %s\nWebhook: POST /api/webhooks/%s\n", job.NotificationTrigger, job.WebhookToken)
			if script := strings.TrimSpace(job.PostScript); script != "" {
				fmt.Fprintf(&b, "Post-sync script (%s):\n%s\n", job.PostScriptWhen, script)
			}
			if len(scheduleViews) == 0 {
				b.WriteString("Schedules: none\n")
			} else {
				b.WriteString("Schedules:\n")
				for _, sc := range scheduleViews {
					fmt.Fprintf(&b, "- #%d %s %q (enabled=%t, next %s)\n", sc.ID, sc.Name, sc.Cron, sc.Enabled, sc.NextRun)
				}
			}
			if len(runs) == 0 {
				b.WriteString("Runs: none yet\n")
			} else {
				b.WriteString("Recent runs:\n")
				for _, run := range runs {
					runViews = append(runViews, toRunView(run))
					fmt.Fprintf(&b, "- #%d %s (%s, %s)\n", run.ID, run.Status, run.Trigger, store.FormatTime(run.QueuedAt))
				}
			}
			return map[string]any{"job": view, "schedules": scheduleViews, "recent_runs": runViews}, b.String(), nil
		},
	}
}

func (s *Server) triggerSyncTool() *tool {
	return &tool{
		name:        "trigger_sync",
		description: "Start a sync job now. The run is asynchronous: poll get_run with the returned run_id. Use dry_run=true to simulate without changing anything. A job that is already queued or running is not started twice.",
		write:       true,
		schema: object(map[string]any{
			"job_id":  prop("integer", "The sync job id"),
			"dry_run": prop("boolean", "Simulate the transfer without writing (--dry-run)"),
		}, "job_id"),
		run: func(ctx context.Context, user *store.User, args map[string]any) (any, string, error) {
			jobID := argInt(args, "job_id", 0)
			if jobID <= 0 {
				return nil, "", toolError("job_id is required")
			}
			job, err := s.Store.SyncJobByID(ctx, int64(jobID))
			if err != nil {
				return nil, "", toolError("sync job %d does not exist", jobID)
			}
			dryRun := argBool(args, "dry_run")
			run, err := s.Engine.Trigger(ctx, job, store.TriggerAPI, user.ID, user.Name+" (MCP)", dryRun)
			if err != nil {
				return nil, "", toolError("%s", err.Error())
			}
			s.Engine.Audit(ctx, &store.AuditEntry{
				UserID: user.ID, Actor: user.Email, Action: "run.trigger",
				EntityType: "sync_job", EntityID: fmt.Sprint(job.ID),
				Summary: fmt.Sprintf("MCP started run #%d of %s", run.ID, job.Name),
			})

			payload := map[string]any{
				"run":     toRunView(run),
				"job":     toJobView(job),
				"dry_run": run.DryRun,
			}
			text := fmt.Sprintf("Run #%d queued for %s%s. Poll get_run with run_id=%d for the result.",
				run.ID, job.Name, map[bool]string{true: " (dry run)", false: ""}[run.DryRun], run.ID)
			return payload, text, nil
		},
	}
}

func (s *Server) listRunsTool() *tool {
	return &tool{
		name:        "list_runs",
		description: "List recent runs, newest first. Filter by job and by status (success, failed, running, queued, cancelled).",
		write:       false,
		schema: object(map[string]any{
			"job_id": prop("integer", "Only runs of this sync job"),
			"status": enumProp("Only runs with this status", "success", "failed", "running", "queued", "cancelled"),
			"limit":  prop("integer", "How many runs to return (default 20, max 100)"),
		}),
		run: func(ctx context.Context, _ *store.User, args map[string]any) (any, string, error) {
			limit := argInt(args, "limit", 20)
			if limit <= 0 || limit > 100 {
				limit = 20
			}
			runs, total, err := s.Store.ListRuns(ctx, store.RunFilter{
				JobID:  int64(argInt(args, "job_id", 0)),
				Status: argString(args, "status"),
				Limit:  limit,
			})
			if err != nil {
				return nil, "", err
			}
			views := make([]runView, 0, len(runs))
			var b strings.Builder
			fmt.Fprintf(&b, "%d run(s) of %d total:\n", len(runs), total)
			for _, run := range runs {
				views = append(views, toRunView(run))
				fmt.Fprintf(&b, "- #%d %s (%s, %s) %s in %d files, %s\n",
					run.ID, run.JobName, run.Status, run.Trigger,
					store.FormatTime(run.QueuedAt), run.FilesTransferred, humanBytes(run.BytesTransferred))
			}
			return map[string]any{"runs": views, "count": len(views), "total": total}, b.String(), nil
		},
	}
}

func (s *Server) getRunTool() *tool {
	return &tool{
		name:        "get_run",
		description: "Read one run: status, exit code, transferred files and bytes, duration and the tail of the rsync output. Poll this after trigger_sync until the status leaves queued/running.",
		write:       false,
		schema: object(map[string]any{
			"run_id":    prop("integer", "The run id"),
			"log_lines": prop("integer", "How many trailing log lines to include (default 60, max 500)"),
		}, "run_id"),
		run: func(ctx context.Context, _ *store.User, args map[string]any) (any, string, error) {
			runID := argInt(args, "run_id", 0)
			if runID <= 0 {
				return nil, "", toolError("run_id is required")
			}
			run, err := s.Store.RunByID(ctx, int64(runID))
			if err != nil {
				return nil, "", toolError("run %d does not exist", runID)
			}
			lines := argInt(args, "log_lines", 60)
			if lines <= 0 || lines > 500 {
				lines = 60
			}

			view := toRunView(run)
			payload := map[string]any{"run": view, "log": tailLines(run.Log, lines)}

			var b strings.Builder
			fmt.Fprintf(&b, "Run #%d of %s — %s\n", run.ID, run.JobName, run.Status)
			if !run.StartedAt.IsZero() {
				fmt.Fprintf(&b, "Started %s", store.FormatTime(run.StartedAt))
				if !run.FinishedAt.IsZero() {
					fmt.Fprintf(&b, ", finished %s", store.FormatTime(run.FinishedAt))
				}
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%d files, %s, %d ms\n", run.FilesTransferred, humanBytes(run.BytesTransferred), run.DurationMS)
			if run.ErrorMessage != "" {
				fmt.Fprintf(&b, "Error: %s\n", run.ErrorMessage)
			}
			if log := tailLines(run.Log, lines); log != "" {
				fmt.Fprintf(&b, "Log (last %d lines):\n%s\n", lines, log)
			}
			return payload, b.String(), nil
		},
	}
}

func (s *Server) cancelRunTool() *tool {
	return &tool{
		name:        "cancel_run",
		description: "Cancel a queued or running run. rsync is stopped and the run is marked cancelled.",
		write:       true,
		schema: object(map[string]any{
			"run_id": prop("integer", "The run id"),
		}, "run_id"),
		run: func(ctx context.Context, user *store.User, args map[string]any) (any, string, error) {
			runID := argInt(args, "run_id", 0)
			if runID <= 0 {
				return nil, "", toolError("run_id is required")
			}
			run, err := s.Store.RunByID(ctx, int64(runID))
			if err != nil {
				return nil, "", toolError("run %d does not exist", runID)
			}
			if run.Status != store.RunQueued && run.Status != store.RunRunning {
				return nil, "", toolError("run %d is already %s", runID, run.Status)
			}
			if err := s.Engine.Cancel(ctx, run.ID); err != nil {
				return nil, "", toolError("%s", err.Error())
			}
			s.Engine.Audit(ctx, &store.AuditEntry{
				UserID: user.ID, Actor: user.Email, Action: "run.cancel",
				EntityType: "run", EntityID: fmt.Sprint(run.ID),
				Summary: fmt.Sprintf("MCP cancelled run #%d of %s", run.ID, run.JobName),
			})
			return map[string]any{"run": toRunView(run), "cancelled": true},
				fmt.Sprintf("Cancellation requested for run #%d (%s).", run.ID, run.JobName), nil
		},
	}
}

func (s *Server) listRemotesTool() *tool {
	return &tool{
		description: "List the SSH endpoints (remotes) that sync jobs can pull from or push to. Credentials are never included.",
		name:        "list_remotes",
		write:       false,
		schema:      object(map[string]any{}),
		run: func(ctx context.Context, _ *store.User, _ map[string]any) (any, string, error) {
			remotes, err := s.Store.ListRemotes(ctx)
			if err != nil {
				return nil, "", err
			}
			type remoteView struct {
				ID       int64  `json:"id"`
				Name     string `json:"name"`
				Host     string `json:"host"`
				Port     int    `json:"port"`
				User     string `json:"username"`
				Auth     string `json:"auth"`
				BasePath string `json:"base_path,omitempty"`
			}
			views := make([]remoteView, 0, len(remotes))
			var b strings.Builder
			fmt.Fprintf(&b, "%d remote(s):\n", len(remotes))
			for _, remote := range remotes {
				views = append(views, remoteView{
					ID: remote.ID, Name: remote.Name, Host: remote.Host, Port: remote.Port,
					User: remote.Username, Auth: remote.AuthType, BasePath: remote.Path,
				})
				fmt.Fprintf(&b, "- #%d %s: %s@%s:%d (%s)%s\n", remote.ID, remote.Name,
					remote.Username, remote.Host, remote.Port, remote.AuthLabel(), prefix(" base ", remote.Path))
			}
			return map[string]any{"remotes": views, "count": len(views)}, b.String(), nil
		},
	}
}

func (s *Server) overviewTool() *tool {
	return &tool{
		name:        "get_overview",
		description: "Summarise the instance: number of jobs, runs in the last 24 hours, success rate and transferred volume. A good first call.",
		write:       false,
		schema:      object(map[string]any{}),
		run: func(ctx context.Context, _ *store.User, _ map[string]any) (any, string, error) {
			counters, err := s.Store.Counters(ctx)
			if err != nil {
				return nil, "", err
			}
			jobs, err := s.Store.CountSyncJobs(ctx)
			if err != nil {
				return nil, "", err
			}
			enabled, err := s.Store.CountEnabledJobs(ctx)
			if err != nil {
				return nil, "", err
			}
			payload := map[string]any{
				"sync_jobs":         jobs,
				"sync_jobs_enabled": enabled,
				"runs_total":        counters.Total,
				"runs_24h":          counters.Last24h,
				"success_24h":       counters.Success24h,
				"failed_24h":        counters.Failed24h,
				"running":           counters.Running,
				"queued":            counters.Queued,
				"success_rate":      counters.SuccessRate(),
				"bytes_24h":         counters.Bytes24h,
				"bytes_total":       counters.BytesTotal,
				"files_24h":         counters.Files24h,
			}
			text := fmt.Sprintf("%d sync jobs (%d enabled). Last 24 h: %d runs, %d succeeded, %d failed, %s transferred. Success rate %.1f%%.",
				jobs, enabled, counters.Last24h, counters.Success24h, counters.Failed24h,
				humanBytes(counters.Bytes24h), counters.SuccessRate())
			return payload, text, nil
		},
	}
}

// --- small helpers ---------------------------------------------------------

// nextRun computes when a schedule fires next, from its last run.
func nextRun(expr string, sc *store.Schedule) (time.Time, error) {
	from := sc.LastRunAt
	if from.IsZero() {
		from = sc.CreatedAt
	}
	if from.IsZero() {
		from = time.Now()
	}
	return engine.NextRun(expr, from)
}

func prefix(prefix, value string) string {
	if value == "" {
		return ""
	}
	return prefix + value
}

func tailLines(log string, lines int) string {
	if log == "" {
		return ""
	}
	all := strings.Split(strings.TrimRight(log, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

// humanBytes formats a byte count for the text summaries.
func humanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", value, units[i])
}

// ToolSummary describes one tool without its schema, for documentation pages.
type ToolSummary struct {
	Name        string
	Description string
	Write       bool
}

// Summaries lists the exposed tools in registration order.
func (s *Server) Summaries() []ToolSummary {
	s.registerTools()
	out := make([]ToolSummary, 0, len(s.tools))
	for _, t := range s.tools {
		out = append(out, ToolSummary{Name: t.name, Description: t.description, Write: t.write})
	}
	return out
}
