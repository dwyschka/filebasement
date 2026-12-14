package web

import (
	"embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/filebasement/filebasement/internal/engine"
	"github.com/filebasement/filebasement/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// appInfo is the subset of configuration every template may read.
type appInfo struct {
	Name    string
	Version string
	// Assets is the cache-busting hash of the embedded CSS/JS.
	Assets string
}

// Flash is a one-shot message rendered as a toast.
type Flash struct {
	Kind    string `json:"k"`
	Message string `json:"m"`
}

// basePage is embedded in every page's data so the layout can render.
type basePage struct {
	Title string
	Nav   string
	// Tab marks the active tab of the configuration section.
	Tab     string
	User    *store.User
	CSRF    string
	Flash   []Flash
	App     appInfo
	HideNav bool
}

// templateCache holds the parsed set per page file.
type templateCache struct {
	mu sync.Mutex
	m  map[string]*template.Template
}

func (c *templateCache) get(page string, funcs template.FuncMap) (*template.Template, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*template.Template{}
	}
	if t, ok := c.m[page]; ok {
		return t, nil
	}

	files := []string{"templates/layout.html", "templates/partials.html", "templates/" + page}
	t, err := template.New("layout").Funcs(funcs).ParseFS(templateFS, files...)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", page, err)
	}
	c.m[page] = t
	return t, nil
}

// render writes a page. Pages embed basePage; layouts read it directly.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Pages are generated per request; never reuse them after a deploy.
	w.Header().Set("Cache-Control", "no-store")

	tmpl, err := s.templates.get(page, s.funcs())
	if err != nil {
		s.Log.Error("render", "page", page, "error", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(status)
	if err := tmpl.ExecuteTemplate(w, "layout", s.withBase(r, data)); err != nil {
		s.Log.Error("execute", "page", page, "error", err)
	}
}

// renderAuth renders the minimal layout used by login and first-run setup.
func (s *Server) renderAuth(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	tmpl, err := s.templates.get(page, s.funcs())
	if err != nil {
		s.Log.Error("render auth", "page", page, "error", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	if err := tmpl.ExecuteTemplate(w, "auth-layout", s.withBase(r, data)); err != nil {
		s.Log.Error("execute auth", "page", page, "error", err)
	}
}

// withBase injects the shared fields through a small reflective shim: pages
// provide Base() *basePage.
type hasBase interface{ Base() *basePage }

func (s *Server) withBase(r *http.Request, data any) any {
	if hb, ok := data.(hasBase); ok {
		bp := hb.Base()
		if bp.App.Name == "" {
			bp.App = appInfo{Name: s.Cfg.AppName, Version: s.Cfg.Version}
		}
		bp.App.Assets = s.assets
		bp.Flash = s.takeFlash(r)
		if u, ok := userFrom(r.Context()); ok && bp.User == nil {
			bp.User = u
		}
		if bp.CSRF == "" {
			bp.CSRF = csrfFrom(r.Context())
		}
	}
	return data
}

func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"icon":        icon,
		"logo":        logo,
		"fmtTime":     fmtTime,
		"fmtDate":     fmtDate,
		"fmtDur":      fmtDur,
		"fmtBytes":    fmtBytes,
		"fmtNum":      fmtNum,
		"ago":         ago,
		"statusClass": statusClass,
		"statusLabel": statusLabel,
		"cronDesc":    engine.DescribeCron,
		"cronNext":    cronNext,
		"add":         func(a, b int) int { return a + b },
		"sub":         func(a, b int) int { return a - b },
		"dict":        dict,
		"has":         hasString,
		"list":        func(values ...string) []string { return values },
		"barPct":      barPct,
		"i64":         func(n int) int64 { return int64(n) },
		"truncate":    truncate,
		"channelType": store.ChannelTypeLabel,
	}
}

func dict(values ...any) (map[string]any, error) {
	if len(values)%2 != 0 {
		return nil, fmt.Errorf("dict needs an even number of arguments")
	}
	out := make(map[string]any, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		key, ok := values[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict keys must be strings")
		}
		out[key] = values[i+1]
	}
	return out, nil
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("02 Jan 2006 15:04")
}

func fmtDate(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("02 Jan 2006")
}

func fmtDur(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

func fmtBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func fmtNum(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out []string
	for len(s) > 3 {
		out = append([]string{s[len(s)-3:]}, out...)
		s = s[:len(s)-3]
	}
	out = append([]string{s}, out...)
	joined := strings.Join(out, " ")
	if neg {
		return "-" + joined
	}
	return joined
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	future := d < 0
	if future {
		d = -d
	}
	var label string
	switch {
	case d < time.Minute:
		label = "just now"
		if future {
			label = "in a moment"
		}
		return label
	case d < time.Hour:
		n := int(d.Minutes())
		label = plural(n, "minute")
	case d < 48*time.Hour:
		n := int(d.Hours())
		label = plural(n, "hour")
	case d < 60*24*time.Hour:
		n := int(d.Hours() / 24)
		label = plural(n, "day")
	default:
		n := int(d.Hours() / 24)
		label = plural(n, "month")
		if n >= 60 {
			label = plural(n/30, "month")
		}
	}
	if future {
		return "in " + label
	}
	return label + " ago"
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func statusClass(status string) string {
	switch status {
	case store.RunSuccess:
		return "badge-success"
	case store.RunFailed:
		return "badge-error"
	case store.RunRunning:
		return "badge-info"
	case store.RunQueued:
		return "badge-warning"
	case store.RunCancelled:
		return "badge-outline"
	}
	return "badge-outline"
}

func statusLabel(status string) string {
	switch status {
	case store.RunSuccess:
		return "Success"
	case store.RunFailed:
		return "Failed"
	case store.RunRunning:
		return "Running"
	case store.RunQueued:
		return "Queued"
	case store.RunCancelled:
		return "Cancelled"
	}
	if status == "" {
		return "Never run"
	}
	return status
}

func cronNext(expr string) string {
	next, err := engine.NextRun(expr, time.Now())
	if err != nil {
		return "—"
	}
	return ago(next)
}

func hasString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// barPct scales a value against the largest bar in the chart.
func barPct(value, max int64) int {
	if max <= 0 {
		return 0
	}
	p := int(math.Round(float64(value) / float64(max) * 100))
	if p < 1 && value > 0 {
		p = 1
	}
	return p
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
