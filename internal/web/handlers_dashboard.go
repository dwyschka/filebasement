package web

import (
	"net/http"

	"github.com/filebasement/filebasement/internal/store"
)

type dashboardPage struct {
	basePage
	Counters    *store.RunCounters
	Activity    []store.DayActivity
	MaxActivity int64
	RecentRuns  []*store.Run
	Jobs        []*store.SyncJob
	Audit       []*store.AuditEntry
	JobsEnabled int
}

func (p *dashboardPage) Base() *basePage { return &p.basePage }

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}

	counters, err := s.Store.Counters(r.Context())
	if err != nil {
		s.Log.Error("dashboard counters", "error", err)
		counters = &store.RunCounters{}
	}
	activity, err := s.Store.ActivityByDay(r.Context(), 14)
	if err != nil {
		s.Log.Error("dashboard activity", "error", err)
	}
	var maxActivity int64
	for _, day := range activity {
		if total := int64(day.Success + day.Failed); total > maxActivity {
			maxActivity = total
		}
	}
	runs, err := s.Store.RecentRuns(r.Context(), 8)
	if err != nil {
		s.Log.Error("dashboard runs", "error", err)
	}
	jobs, err := s.Store.ListSyncJobs(r.Context(), store.JobFilter{})
	if err != nil {
		s.Log.Error("dashboard jobs", "error", err)
	}
	enabled, _ := s.Store.CountEnabledJobs(r.Context())

	var audit []*store.AuditEntry
	if user.Role.IsAdmin() {
		audit, _ = s.Store.RecentAudit(r.Context(), 6)
	}

	s.render(w, r, http.StatusOK, "dashboard.html", &dashboardPage{
		basePage:    s.page(r, "Dashboard", "dashboard"),
		Counters:    counters,
		Activity:    activity,
		MaxActivity: maxActivity,
		RecentRuns:  runs,
		Jobs:        jobs,
		Audit:       audit,
		JobsEnabled: enabled,
	})
}
