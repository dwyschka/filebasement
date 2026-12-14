package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/filebasement/filebasement/internal/store"
)

type runsPage struct {
	basePage
	Runs    []*store.Run
	Jobs    []*store.SyncJob
	Status  string
	JobID   int64
	Pager   *pagination
	Running int
}

func (p *runsPage) Base() *basePage { return &p.basePage }

func (s *Server) runsIndex(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	query := r.URL.Query()
	status := query.Get("status")
	if status == "" {
		status = "all"
	}
	jobID := parseID(query.Get("job"))
	page := intParam(query, "page", 1)
	perPage := 30

	runs, total, err := s.Store.ListRuns(r.Context(), store.RunFilter{
		JobID: jobID, Status: status, Limit: perPage, Offset: (page - 1) * perPage,
	})
	if err != nil {
		s.Log.Error("list runs", "error", err)
		http.Error(w, "could not load runs", http.StatusInternalServerError)
		return
	}
	jobs, _ := s.Store.ListSyncJobs(r.Context(), store.JobFilter{})

	filtered := url.Values{}
	if status != "all" {
		filtered.Set("status", status)
	}
	if jobID > 0 {
		filtered.Set("job", strconv.FormatInt(jobID, 10))
	}

	s.render(w, r, http.StatusOK, "runs_index.html", &runsPage{
		basePage: s.page(r, "Runs", "runs"),
		Runs:     runs,
		Jobs:     jobs,
		Status:   status,
		JobID:    jobID,
		Pager:    newPagination(page, perPage, total, "/runs", filtered.Encode()),
	})
}

type runPage struct {
	basePage
	Run       *store.Run
	Job       *store.SyncJob
	CanCancel bool
}

func (p *runPage) Base() *basePage { return &p.basePage }

func (s *Server) runShow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	run, err := s.Store.RunByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This run does not exist.")
		return
	}
	job, err := s.Store.SyncJobByID(r.Context(), run.SyncJobID)
	if err != nil {
		job = &store.SyncJob{ID: run.SyncJobID, Name: run.JobName}
	}
	s.render(w, r, http.StatusOK, "run_show.html", &runPage{
		basePage:  s.page(r, "Run #"+itoa64(run.ID), "runs"),
		Run:       run,
		Job:       job,
		CanCancel: run.Status == store.RunQueued || run.Status == store.RunRunning,
	})
}

// runStatus feeds the live log poller.
func (s *Server) runStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	run, err := s.Store.RunByID(r.Context(), pathID(r, "id"))
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "run not found")
		return
	}
	meta := ""
	if !run.StartedAt.IsZero() {
		meta = "Started " + ago(run.StartedAt)
		if !run.FinishedAt.IsZero() {
			meta += " · took " + fmtDur(run.Duration()) + " · " + fmtBytes(run.BytesTransferred) + " · " + fmtNum(run.FilesTransferred) + " files"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           run.ID,
		"status":       run.Status,
		"status_label": statusLabel(run.Status),
		"status_class": strings.Replace(statusClass(run.Status), "badge-", "", 1),
		"meta":         meta,
		"log":          run.Log,
		"reload":       run.Status != store.RunQueued && run.Status != store.RunRunning,
	})
}

func (s *Server) runCancel(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	run, err := s.Store.RunByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This run does not exist.")
		return
	}
	if err := s.Engine.Cancel(r.Context(), run.ID); err != nil {
		s.redirect(w, r, "/runs/"+itoa64(run.ID), "error", "Could not cancel the run: "+err.Error())
		return
	}
	s.audit(r, "run.cancel", "run", itoa64(run.ID), "Cancelled run #"+itoa64(run.ID)+" of "+run.JobName)
	s.redirect(w, r, "/runs/"+itoa64(run.ID), "success", "Cancellation requested.")
}

// runLog streams the stored log as a download.
func (s *Server) runLog(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	run, err := s.Store.RunByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This run does not exist.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=run-"+itoa64(run.ID)+".log")
	w.Write([]byte(run.Log))
}
