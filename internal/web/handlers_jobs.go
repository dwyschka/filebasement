package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/dwyschka/filebasement/internal/engine"
	"github.com/dwyschka/filebasement/internal/store"
)

type jobsPage struct {
	basePage
	Jobs    []*store.SyncJob
	Search  string
	State   string
	Counts  map[string]int
	Remotes []*store.Remote
}

func (p *jobsPage) Base() *basePage { return &p.basePage }

func (s *Server) jobsIndex(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	search := r.URL.Query().Get("search")
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "all"
	}
	jobs, err := s.Store.ListSyncJobs(r.Context(), store.JobFilter{Search: search, State: state})
	if err != nil {
		s.Log.Error("list jobs", "error", err)
		http.Error(w, "could not load jobs", http.StatusInternalServerError)
		return
	}
	all, _ := s.Store.ListSyncJobs(r.Context(), store.JobFilter{})
	counts := map[string]int{"all": len(all)}
	for _, job := range all {
		if job.Enabled {
			counts["enabled"]++
		} else {
			counts["disabled"]++
		}
		if job.LastRunStatus == store.RunFailed && job.Enabled {
			counts["failing"]++
		}
	}

	s.render(w, r, http.StatusOK, "jobs_index.html", &jobsPage{
		basePage: s.page(r, "Sync Jobs", "jobs"),
		Jobs:     jobs,
		Search:   search,
		State:    state,
		Counts:   counts,
	})
}

// jobFormPage is shared by the create and edit screens.
type jobFormPage struct {
	basePage
	Job       *store.SyncJob
	Remotes   []*store.Remote
	Channels  []*store.NotificationChannel
	Selected  map[int64]bool
	IsNew     bool
	Error     string
	Preview   string
	Schedules []*store.Schedule
}

func (p *jobFormPage) Base() *basePage { return &p.basePage }

func (s *Server) jobNew(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	remotes, _ := s.Store.ListRemotes(r.Context())
	channels, _ := s.Store.ListChannels(r.Context())

	s.render(w, r, http.StatusOK, "job_form.html", &jobFormPage{
		basePage: s.page(r, "New sync job", "jobs"),
		Job: &store.SyncJob{
			Enabled: true, Archive: true, Compress: true,
			SourceType: "remote", DestinationType: "local",
			NotificationTrigger: "failure", NotificationSelection: "all",
			PostScriptWhen: engine.PostScriptOnSuccess,
		},
		Remotes:  remotes,
		Channels: channels,
		Selected: map[int64]bool{},
		IsNew:    true,
	})
}

func (s *Server) jobEdit(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	remotes, _ := s.Store.ListRemotes(r.Context())
	channels, _ := s.Store.ListChannels(r.Context())
	selected := map[int64]bool{}
	for _, c := range job.Channels {
		selected[c.ID] = true
	}
	preview := ""
	if cmd, err := s.Engine.PreviewCommand(job, job.DryRun); err == nil {
		preview = cmd.Display
	}
	schedules, _ := s.Store.SchedulesForJob(r.Context(), job.ID)

	s.render(w, r, http.StatusOK, "job_form.html", &jobFormPage{
		basePage:  s.page(r, "Edit "+job.Name, "jobs"),
		Job:       job,
		Remotes:   remotes,
		Channels:  channels,
		Selected:  selected,
		Preview:   preview,
		Schedules: schedules,
	})
}

func (s *Server) jobShow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	schedules, _ := s.Store.SchedulesForJob(r.Context(), job.ID)
	runs, _, _ := s.Store.ListRuns(r.Context(), store.RunFilter{JobID: job.ID, Limit: 12})
	channels, _ := s.Store.ListChannels(r.Context())
	preview := ""
	if cmd, err := s.Engine.PreviewCommand(job, job.DryRun); err == nil {
		preview = cmd.Display
	}

	webhookURL := s.absoluteURL(r, "/api/webhooks/"+job.WebhookToken)

	s.render(w, r, http.StatusOK, "job_show.html", &jobShowPage{
		basePage:   s.page(r, job.Name, "jobs"),
		Job:        job,
		Schedules:  schedules,
		Runs:       runs,
		Channels:   channels,
		Preview:    preview,
		WebhookURL: webhookURL,
	})
}

type jobShowPage struct {
	basePage
	Job        *store.SyncJob
	Schedules  []*store.Schedule
	Runs       []*store.Run
	Channels   []*store.NotificationChannel
	Preview    string
	WebhookURL string
}

func (p *jobShowPage) Base() *basePage { return &p.basePage }

// jobInputFromForm validates the job form.
func (s *Server) jobInputFromForm(r *http.Request) (store.SyncJobInput, []string) {
	v := r.PostForm
	in := store.SyncJobInput{
		Name:                  trimmed(v, "name"),
		Description:           trimmed(v, "description"),
		SourceType:            defaultString(trimmed(v, "source_type"), "remote"),
		SourceRemoteID:        parseID(v.Get("source_remote_id")),
		SourcePath:            trimmed(v, "source_path"),
		DestinationType:       defaultString(trimmed(v, "destination_type"), "local"),
		DestinationRemoteID:   parseID(v.Get("destination_remote_id")),
		DestinationPath:       trimmed(v, "destination_path"),
		Enabled:               boolField(v, "enabled"),
		DryRun:                boolField(v, "dry_run"),
		Archive:               boolField(v, "archive"),
		DeleteExtra:           boolField(v, "delete_extra"),
		Compress:              boolField(v, "compress"),
		Checksum:              boolField(v, "checksum"),
		BandwidthLimitKB:      intParam(v, "bandwidth_limit_kb", 0),
		ExcludePatterns:       strings.TrimSpace(v.Get("exclude_patterns")),
		ExtraArgs:             strings.TrimSpace(v.Get("extra_args")),
		NotificationTrigger:   defaultString(trimmed(v, "notification_trigger"), "failure"),
		NotificationSelection: defaultString(trimmed(v, "notification_selection"), "all"),
		PostScript:            strings.TrimSpace(v.Get("post_script")),
		PostScriptWhen:        engine.NormalisePostScriptWhen(v.Get("post_script_when")),
	}
	in.CreatedBy = 0
	for _, raw := range v["channel_ids"] {
		if id := parseID(raw); id > 0 {
			in.ChannelIDs = append(in.ChannelIDs, id)
		}
	}

	var problems []string
	if in.Name == "" {
		problems = append(problems, "A name is required.")
	}
	if in.SourcePath == "" {
		problems = append(problems, "The source path is required.")
	}
	if in.DestinationPath == "" {
		problems = append(problems, "The destination path is required.")
	}
	if in.SourceType == "remote" && in.SourceRemoteID == 0 {
		problems = append(problems, "Pick the remote the files come from.")
	}
	if in.DestinationType == "remote" && in.DestinationRemoteID == 0 {
		problems = append(problems, "Pick the remote the files go to.")
	}
	if in.SourceType == "remote" && in.DestinationType == "remote" {
		problems = append(problems, "Remote to remote transfers are not supported; use a local staging path.")
	}
	if in.BandwidthLimitKB < 0 {
		in.BandwidthLimitKB = 0
	}
	switch in.NotificationTrigger {
	case "always", "failure", "never":
	default:
		in.NotificationTrigger = "failure"
	}
	switch in.NotificationSelection {
	case "all", "selected":
	default:
		in.NotificationSelection = "all"
	}
	if len(in.ExtraArgs) > 2000 {
		problems = append(problems, "The extra arguments are too long.")
	}
	if len(in.PostScript) > 20000 {
		problems = append(problems, "The post-sync script is too long (20000 characters at most).")
	}
	return in, problems
}

func (s *Server) jobCreate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirect(w, r, "/jobs/new", "error", "Malformed form submission.")
		return
	}
	in, problems := s.jobInputFromForm(r)
	if len(problems) > 0 {
		s.redirect(w, r, "/jobs/new", "error", strings.Join(problems, " "))
		return
	}
	in.CreatedBy = user.ID

	job, err := s.Store.CreateSyncJob(r.Context(), in)
	if err != nil {
		s.Log.Error("create job", "error", err)
		s.redirect(w, r, "/jobs/new", "error", "Could not save the job: "+err.Error())
		return
	}
	s.audit(r, "sync_job.create", "sync_job", itoa64(job.ID), "Created sync job "+job.Name)
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Sync job created.")
}

func (s *Server) jobUpdate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID)+"/edit", "error", "Malformed form submission.")
		return
	}
	in, problems := s.jobInputFromForm(r)
	if len(problems) > 0 {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID)+"/edit", "error", strings.Join(problems, " "))
		return
	}
	if err := s.Store.UpdateSyncJob(r.Context(), job.ID, in); err != nil {
		s.Log.Error("update job", "error", err)
		s.redirect(w, r, "/jobs/"+itoa64(job.ID)+"/edit", "error", "Could not save the job: "+err.Error())
		return
	}
	s.audit(r, "sync_job.update", "sync_job", itoa64(job.ID), "Updated sync job "+in.Name)
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Sync job saved.")
}

func (s *Server) jobToggle(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	next := !job.Enabled
	if err := s.Store.SetSyncJobEnabled(r.Context(), job.ID, next); err != nil {
		s.redirect(w, r, "/jobs", "error", "Could not change the job state.")
		return
	}
	action := "sync_job.disable"
	state := "disabled"
	if next {
		action = "sync_job.enable"
		state = "enabled"
	}
	s.audit(r, action, "sync_job", itoa64(job.ID), "Set "+job.Name+" to "+state)
	s.back(w, r, "/jobs/"+itoa64(job.ID))
}

func (s *Server) jobRun(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	_ = r.ParseForm()
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	dryRun := boolField(r.PostForm, "dry_run")
	run, err := s.Engine.Trigger(r.Context(), job, store.TriggerManual, user.ID, user.Name, dryRun)
	if err != nil {
		s.audit(r, "run.trigger_failed", "sync_job", itoa64(job.ID), "Failed to start "+job.Name+": "+err.Error())
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not start the sync: "+err.Error())
		return
	}
	label := "Started run of " + job.Name
	if dryRun || job.DryRun {
		label += " (dry run)"
	}
	s.audit(r, "run.trigger", "sync_job", itoa64(job.ID), label)
	s.redirect(w, r, "/runs/"+itoa64(run.ID), "success", "Run #"+itoa64(run.ID)+" queued.")
}

func (s *Server) jobRotateToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	if _, err := s.Store.RegenerateWebhookToken(r.Context(), job.ID); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not rotate the token.")
		return
	}
	s.audit(r, "sync_job.rotate_webhook", "sync_job", itoa64(job.ID), "Rotated the webhook token of "+job.Name)
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Webhook token rotated.")
}

func (s *Server) jobDelete(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	if err := s.Store.DeleteSyncJob(r.Context(), job.ID); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not delete the job: "+err.Error())
		return
	}
	s.audit(r, "sync_job.delete", "sync_job", itoa64(job.ID), "Deleted sync job "+job.Name+" with its schedules and runs")
	s.redirect(w, r, "/jobs", "success", "Sync job \""+job.Name+"\" deleted.")
}

// --- schedules -------------------------------------------------------------

func (s *Server) scheduleCreate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	_ = r.ParseForm()
	name := defaultString(trimmed(r.PostForm, "name"), "Schedule")
	cron := trimmed(r.PostForm, "cron")
	if err := engine.ValidateCron(cron); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", err.Error()+" — use five fields, e.g. \"0 3 * * *\".")
		return
	}
	sch, err := s.Store.CreateSchedule(r.Context(), job.ID, name, cron, true, user.ID)
	if err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not add the schedule.")
		return
	}
	s.audit(r, "schedule.create", "schedule", itoa64(sch.ID), "Added schedule "+name+" ("+cron+") to "+job.Name)
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Schedule added.")
}

func (s *Server) scheduleUpdate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	scheduleID := pathID(r, "scheduleID")
	_ = r.ParseForm()
	cron := trimmed(r.PostForm, "cron")
	if err := engine.ValidateCron(cron); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", err.Error())
		return
	}
	enabled := boolField(r.PostForm, "enabled")
	if err := s.Store.UpdateSchedule(r.Context(), scheduleID, defaultString(trimmed(r.PostForm, "name"), "Schedule"), cron, enabled); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not save the schedule.")
		return
	}
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	s.audit(r, "schedule.update", "schedule", itoa64(scheduleID), "Updated schedule of "+job.Name+" ("+cron+", "+state+")")
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Schedule saved.")
}

func (s *Server) scheduleDelete(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This sync job does not exist.")
		return
	}
	scheduleID := pathID(r, "scheduleID")
	if err := s.Store.DeleteSchedule(r.Context(), scheduleID); err != nil {
		s.redirect(w, r, "/jobs/"+itoa64(job.ID), "error", "Could not delete the schedule.")
		return
	}
	s.audit(r, "schedule.delete", "schedule", itoa64(scheduleID), "Deleted a schedule of "+job.Name)
	s.redirect(w, r, "/jobs/"+itoa64(job.ID), "success", "Schedule deleted.")
}

// --- small helpers ---------------------------------------------------------

func parseID(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, message string) {
	s.render(w, r, http.StatusNotFound, "error.html", &errorPage{
		basePage: s.page(r, "Not found", ""),
		Code:     http.StatusNotFound,
		Message:  message,
	})
}

func (s *Server) absoluteURL(r *http.Request, path string) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if s.Cfg.AppURL != "" {
		return strings.TrimRight(s.Cfg.AppURL, "/") + path
	}
	return fmt.Sprintf("%s://%s%s", scheme, host, path)
}
