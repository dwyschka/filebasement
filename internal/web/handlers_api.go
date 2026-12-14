package web

import (
	"net/http"
	"strings"

	"github.com/filebasement/filebasement/internal/store"
)

// webhookTrigger starts a sync job from an unguessable per-job token:
//
//	POST /api/webhooks/{token}
//
// Optional body: {"dry_run": true}
func (s *Server) webhookTrigger(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	job, err := s.Store.SyncJobByWebhookToken(r.Context(), token)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "unknown webhook token")
		return
	}
	if !job.Enabled {
		writeAPIError(w, http.StatusConflict, "this sync job is disabled")
		return
	}

	dryRun := false
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") && r.ContentLength > 0 {
		var payload struct {
			DryRun bool `json:"dry_run"`
		}
		_ = decodeJSON(r, &payload)
		dryRun = payload.DryRun
	}

	run, err := s.Engine.Trigger(r.Context(), job, store.TriggerWebhook, 0, "Webhook", dryRun)
	if err != nil {
		s.audit(r, "run.trigger_failed", "sync_job", itoa64(job.ID), "Webhook trigger of "+job.Name+" failed: "+err.Error())
		writeAPIError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, "run.trigger", "sync_job", itoa64(job.ID), "Webhook started run #"+itoa64(run.ID)+" of "+job.Name)

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":      true,
		"run_id":  run.ID,
		"job_id":  job.ID,
		"job":     job.Name,
		"status":  run.Status,
		"dry_run": run.DryRun,
		"links":   map[string]string{"run": s.absoluteURL(r, "/runs/"+itoa64(run.ID))},
	})
}

// --- REST API --------------------------------------------------------------

// apiUser authenticates the bearer token used by /api/v1.
func (s *Server) apiUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		writeAPIError(w, http.StatusUnauthorized, "missing bearer token")
		return nil, false
	}
	secret := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	user, err := s.Store.UserForAPIToken(r.Context(), secret)
	if err != nil {
		writeAPIError(w, http.StatusUnauthorized, "invalid or expired token")
		return nil, false
	}
	return user, true
}

func (s *Server) apiListJobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiUser(w, r); !ok {
		return
	}
	jobs, err := s.Store.ListSyncJobs(r.Context(), store.JobFilter{Search: r.URL.Query().Get("search")})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, jobJSON(job))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "count": len(out)})
}

func (s *Server) apiGetJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiUser(w, r); !ok {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "job not found")
		return
	}
	schedules, _ := s.Store.SchedulesForJob(r.Context(), job.ID)
	schedJSON := make([]map[string]any, 0, len(schedules))
	for _, sch := range schedules {
		schedJSON = append(schedJSON, map[string]any{
			"id": sch.ID, "name": sch.Name, "cron": sch.Cron, "enabled": sch.Enabled,
			"last_run_at": store.FormatTime(sch.LastRunAt),
		})
	}
	payload := jobJSON(job)
	payload["schedules"] = schedJSON
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) apiRunJob(w http.ResponseWriter, r *http.Request) {
	user, ok := s.apiUser(w, r)
	if !ok {
		return
	}
	if !user.Role.CanWrite() {
		writeAPIError(w, http.StatusForbidden, "this token's owner may not trigger runs")
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "job not found")
		return
	}
	dryRun := false
	if r.ContentLength > 0 {
		var payload struct {
			DryRun bool `json:"dry_run"`
		}
		_ = decodeJSON(r, &payload)
		dryRun = payload.DryRun
	}
	run, err := s.Engine.Trigger(r.Context(), job, store.TriggerAPI, user.ID, user.Name+" (API)", dryRun)
	if err != nil {
		writeAPIError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, "run.trigger", "sync_job", itoa64(job.ID), "API started run #"+itoa64(run.ID)+" of "+job.Name)
	writeJSON(w, http.StatusAccepted, runJSON(run))
}

func (s *Server) apiListRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiUser(w, r); !ok {
		return
	}
	runs, total, err := s.Store.ListRuns(r.Context(), store.RunFilter{
		JobID:  parseID(r.URL.Query().Get("job")),
		Status: r.URL.Query().Get("status"),
		Limit:  intParam(r.URL.Query(), "limit", 25),
		Offset: intParam(r.URL.Query(), "offset", 0),
	})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		out = append(out, runJSON(run))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "count": len(out), "total": total})
}

func (s *Server) apiGetRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiUser(w, r); !ok {
		return
	}
	run, err := s.Store.RunByID(r.Context(), pathID(r, "id"))
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "run not found")
		return
	}
	payload := runJSON(run)
	payload["log"] = run.Log
	writeJSON(w, http.StatusOK, payload)
}

func jobJSON(job *store.SyncJob) map[string]any {
	return map[string]any{
		"id":                 job.ID,
		"name":               job.Name,
		"description":        job.Description,
		"enabled":            job.Enabled,
		"source":             job.SourceLabel(),
		"destination":        job.DestinationLabel(),
		"mode":               job.ModeLabel(),
		"dry_run":            job.DryRun,
		"bandwidth_limit_kb": job.BandwidthLimitKB,
		"delete_extra":       job.DeleteExtra,
		"last_run_at":        store.FormatTime(job.LastRunAt),
		"last_run_status":    job.LastRunStatus,
		"webhook":            "/api/webhooks/" + job.WebhookToken,
		"schedules_count":    job.SchedulesCount,
	}
}

func runJSON(run *store.Run) map[string]any {
	payload := map[string]any{
		"id":                run.ID,
		"job_id":            run.SyncJobID,
		"job":               run.JobName,
		"status":            run.Status,
		"trigger":           run.Trigger,
		"triggered_by":      run.TriggeredByLabel,
		"dry_run":           run.DryRun,
		"queued_at":         store.FormatTime(run.QueuedAt),
		"started_at":        store.FormatTime(run.StartedAt),
		"finished_at":       store.FormatTime(run.FinishedAt),
		"duration_ms":       run.DurationMS,
		"files_transferred": run.FilesTransferred,
		"bytes_transferred": run.BytesTransferred,
		"error":             run.ErrorMessage,
	}
	if run.ExitCode != nil {
		payload["exit_code"] = *run.ExitCode
	}
	return payload
}

func decodeJSON(r *http.Request, target any) error {
	defer r.Body.Close()
	dec := newJSONDecoder(r.Body)
	return dec.Decode(target)
}
