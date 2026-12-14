// Package web is the HTTP layer: routes, sessions, handlers and templates.
package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/filebasement/filebasement/internal/config"
	"github.com/filebasement/filebasement/internal/crypt"
	"github.com/filebasement/filebasement/internal/engine"
	"github.com/filebasement/filebasement/internal/mcp"
	"github.com/filebasement/filebasement/internal/store"
)

// Server holds the dependencies shared by every handler.
type Server struct {
	Cfg       *config.Config
	Store     *store.Store
	Engine    *engine.Engine
	Box       *crypt.Box
	Log       *slog.Logger
	templates *templateCache
	mux       *http.ServeMux
	// mcp serves the Model Context Protocol endpoint at /mcp.
	mcp *mcp.Server
	// assets is the short hash appended to /static URLs so a new build never
	// serves a cached stylesheet together with fresh markup.
	assets string
}

// New builds the router.
func New(cfg *config.Config, st *store.Store, eng *engine.Engine, box *crypt.Box, logger *slog.Logger) *Server {
	s := &Server{
		Cfg:       cfg,
		Store:     st,
		Engine:    eng,
		Box:       box,
		Log:       logger,
		templates: &templateCache{},
		mux:       http.NewServeMux(),
		assets:    assetVersion(),
	}
	// A browser session may use the MCP endpoint too, which makes the
	// inspector tools usable without minting a token first.
	s.mcp = mcp.New(st, eng, cfg, logger, func(r *http.Request) (*store.User, bool) {
		return userFrom(r.Context())
	})
	s.routes()
	return s
}

// Handler returns the fully wrapped http.Handler.
func (s *Server) Handler() http.Handler {
	return s.recoverer(s.logger(s.session(s.csrf(s.mux))))
}

func (s *Server) routes() {
	// public
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", s.staticHandler()))
	s.mux.HandleFunc("GET /favicon.ico", s.favicon)
	s.mux.HandleFunc("GET /favicon.svg", s.favicon)
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.Handle("/mcp", s.mcp.Handler())

	s.mux.HandleFunc("GET /setup", s.setupForm)
	s.mux.HandleFunc("POST /setup", s.setupSubmit)
	s.mux.HandleFunc("GET /login", s.loginForm)
	s.mux.HandleFunc("POST /login", s.loginSubmit)
	s.mux.HandleFunc("POST /logout", s.logout)

	// public API used by external triggers
	s.mux.HandleFunc("POST /api/webhooks/{token}", s.webhookTrigger)
	s.mux.HandleFunc("GET /api/v1/jobs", s.apiListJobs)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.apiGetJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/run", s.apiRunJob)
	s.mux.HandleFunc("GET /api/v1/runs", s.apiListRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.apiGetRun)

	// app
	s.mux.HandleFunc("GET /{$}", s.dashboard)

	s.mux.HandleFunc("GET /jobs", s.jobsIndex)
	s.mux.HandleFunc("GET /jobs/new", s.jobNew)
	s.mux.HandleFunc("POST /jobs", s.jobCreate)
	s.mux.HandleFunc("GET /jobs/{id}", s.jobShow)
	s.mux.HandleFunc("GET /jobs/{id}/edit", s.jobEdit)
	s.mux.HandleFunc("POST /jobs/{id}", s.jobUpdate)
	s.mux.HandleFunc("POST /jobs/{id}/toggle", s.jobToggle)
	s.mux.HandleFunc("POST /jobs/{id}/run", s.jobRun)
	s.mux.HandleFunc("POST /jobs/{id}/token", s.jobRotateToken)
	s.mux.HandleFunc("POST /jobs/{id}/delete", s.jobDelete)
	s.mux.HandleFunc("POST /jobs/{id}/schedules", s.scheduleCreate)
	s.mux.HandleFunc("POST /jobs/{id}/schedules/{scheduleID}", s.scheduleUpdate)
	s.mux.HandleFunc("POST /jobs/{id}/schedules/{scheduleID}/delete", s.scheduleDelete)

	s.mux.HandleFunc("GET /runs", s.runsIndex)
	s.mux.HandleFunc("GET /runs/{id}", s.runShow)
	s.mux.HandleFunc("GET /runs/{id}/status.json", s.runStatus)
	s.mux.HandleFunc("POST /runs/{id}/cancel", s.runCancel)
	s.mux.HandleFunc("GET /runs/{id}/log", s.runLog)

	s.mux.HandleFunc("GET /remotes", s.remotesIndex)
	s.mux.HandleFunc("GET /remotes/new", s.remoteNew)
	s.mux.HandleFunc("POST /remotes", s.remoteCreate)
	s.mux.HandleFunc("GET /remotes/{id}/edit", s.remoteEdit)
	s.mux.HandleFunc("POST /remotes/{id}", s.remoteUpdate)
	s.mux.HandleFunc("POST /remotes/{id}/delete", s.remoteDelete)

	s.mux.HandleFunc("GET /configuration/users", s.usersIndex)
	s.mux.HandleFunc("POST /configuration/users", s.userCreate)
	s.mux.HandleFunc("POST /configuration/users/{id}", s.userUpdate)
	s.mux.HandleFunc("POST /configuration/users/{id}/delete", s.userDelete)

	s.mux.HandleFunc("GET /configuration/notifications", s.channelsIndex)
	s.mux.HandleFunc("POST /configuration/notifications", s.channelSave)
	s.mux.HandleFunc("POST /configuration/notifications/{id}", s.channelSave)
	s.mux.HandleFunc("POST /configuration/notifications/{id}/delete", s.channelDelete)
	s.mux.HandleFunc("POST /configuration/notifications/{id}/test", s.channelTest)

	s.mux.HandleFunc("GET /configuration/webhooks", s.webhooksIndex)
	s.mux.HandleFunc("POST /configuration/webhooks", s.webhookSave)
	s.mux.HandleFunc("POST /configuration/webhooks/{id}", s.webhookSave)
	s.mux.HandleFunc("POST /configuration/webhooks/{id}/delete", s.webhookDelete)
	s.mux.HandleFunc("POST /configuration/webhooks/{id}/test", s.webhookTest)

	s.mux.HandleFunc("GET /configuration/tokens", s.tokensIndex)
	s.mux.HandleFunc("POST /configuration/tokens", s.tokenCreate)
	s.mux.HandleFunc("POST /configuration/tokens/{id}/delete", s.tokenDelete)

	s.mux.HandleFunc("GET /configuration/application", s.applicationIndex)
	s.mux.HandleFunc("POST /configuration/application", s.applicationSave)

	s.mux.HandleFunc("GET /configuration/audit", s.auditIndex)

	s.mux.HandleFunc("GET /settings/profile", s.profileIndex)
	s.mux.HandleFunc("POST /settings/profile", s.profileSave)
	s.mux.HandleFunc("POST /settings/password", s.passwordSave)
}

// assetVersion hashes the embedded assets so their URLs change with every
// build; browsers then cannot mix a stale stylesheet with new markup.
func assetVersion() string {
	sum := sha256.New()
	entries, err := fs.Glob(staticFS, "static/*")
	if err != nil {
		return "dev"
	}
	sort.Strings(entries)
	for _, name := range entries {
		body, err := staticFS.ReadFile(name)
		if err != nil {
			continue
		}
		sum.Write([]byte(name))
		sum.Write(body)
	}
	return hex.EncodeToString(sum.Sum(nil))[:12]
}

// staticHandler serves the embedded CSS and JS. A request carrying the current
// version may be cached forever; anything else is revalidated.
func (s *Server) staticHandler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == s.assets {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("ETag", `"`+s.assets+`"`)
		files.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write([]byte(string(logo())))
}

// --- context helpers -------------------------------------------------------

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
	ctxCSRF
)

func userFrom(ctx context.Context) (*store.User, bool) {
	u, ok := ctx.Value(ctxUser).(*store.User)
	return u, ok
}

func sessionFrom(ctx context.Context) (*store.Session, bool) {
	sess, ok := ctx.Value(ctxSession).(*store.Session)
	return sess, ok
}

func csrfFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxCSRF).(string); ok {
		return v
	}
	return ""
}

// clientIP resolves the caller's address, honouring a single proxy header.
func clientIP(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		parts := strings.Split(fwd, ",")
		return strings.TrimSpace(parts[0])
	}
	if real := r.Header.Get("X-Real-IP"); real != "" {
		return real
	}
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return host
}
