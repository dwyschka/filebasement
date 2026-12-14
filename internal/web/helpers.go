package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// page builds the shared template data.
func (s *Server) page(r *http.Request, title, nav string) basePage {
	user, _ := userFrom(r.Context())
	return basePage{
		Title: title,
		Nav:   nav,
		User:  user,
		CSRF:  csrfFrom(r.Context()),
		App:   appInfo{Name: s.Cfg.AppName, Version: s.Cfg.Version, Assets: s.assets},
	}
}

// configPage builds the shared data of a configuration page, including the
// active tab of that section.
func (s *Server) configPage(r *http.Request, title, tab string) basePage {
	bp := s.page(r, title, "configuration")
	bp.Tab = tab
	return bp
}

// redirect flashes a message and sends the browser on.
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, to, kind, message string) {
	if message != "" {
		s.flash(w, r, kind, message)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// back redirects to the referring page or to a fallback.
func (s *Server) back(w http.ResponseWriter, r *http.Request, fallback string) {
	target := r.Header.Get("Referer")
	if target == "" {
		target = fallback
	} else if u, err := url.Parse(target); err != nil || u.Host != "" && u.Host != r.Host {
		target = fallback
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// pathID parses a numeric path segment.
func pathID(r *http.Request, name string) int64 {
	n, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// intParam reads an optional numeric query/form value.
func intParam(values url.Values, key string, fallback int) int {
	raw := values.Get(key)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

// boolField reports whether a checkbox was submitted.
func boolField(values url.Values, key string) bool {
	switch values.Get(key) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func trimmed(values url.Values, key string) string {
	return strings.TrimSpace(values.Get(key))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// wantsJSON reports whether the caller expects JSON rather than HTML.
func wantsJSON(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// pagination describes a page of rows for the pager partial.
type pagination struct {
	Page    int
	PerPage int
	Total   int
	Base    string
	Query   string
}

// newPagination computes the pager state.
func newPagination(page, perPage, total int, base, query string) *pagination {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 25
	}
	return &pagination{Page: page, PerPage: perPage, Total: total, Base: base, Query: query}
}

// Pages is the number of pages.
func (p *pagination) Pages() int {
	if p.Total == 0 {
		return 1
	}
	return (p.Total + p.PerPage - 1) / p.PerPage
}

// HasPrev reports whether a previous page exists.
func (p *pagination) HasPrev() bool { return p.Page > 1 }

// HasNext reports whether a next page exists.
func (p *pagination) HasNext() bool { return p.Page < p.Pages() }

// PrevPage is the previous page number.
func (p *pagination) PrevPage() int {
	if p.Page <= 1 {
		return 1
	}
	return p.Page - 1
}

// NextPage is the next page number.
func (p *pagination) NextPage() int {
	if p.Page >= p.Pages() {
		return p.Pages()
	}
	return p.Page + 1
}

// URL builds a page link, keeping the current filters.
func (p *pagination) URL(page int) string {
	values, _ := url.ParseQuery(p.Query)
	values.Set("page", strconv.Itoa(page))
	return p.Base + "?" + values.Encode()
}

// From is the 1-based index of the first row on the page.
func (p *pagination) From() int {
	if p.Total == 0 {
		return 0
	}
	return (p.Page-1)*p.PerPage + 1
}

// To is the 1-based index of the last row on the page.
func (p *pagination) To() int {
	end := p.Page * p.PerPage
	if end > p.Total {
		return p.Total
	}
	return end
}

// errorPage renders a standalone error.
type errorPage struct {
	basePage
	Code    int
	Message string
}

// Base implements hasBase.
func (p *errorPage) Base() *basePage { return &p.basePage }

// newJSONDecoder builds the decoder used for the API bodies.
func newJSONDecoder(r io.Reader) *json.Decoder {
	dec := json.NewDecoder(io.LimitReader(r, 1<<20))
	dec.DisallowUnknownFields()
	return dec
}
