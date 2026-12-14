package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/filebasement/filebasement/internal/crypt"
	"github.com/filebasement/filebasement/internal/store"
)

const (
	sessionCookie = "fb_session"
	csrfCookie    = "fb_csrf"
	flashCookie   = "fb_flash"
)

// recoverer turns a panic into a 500 page instead of a dead connection.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.Log.Error("panic", "error", rec, "path", r.URL.Path, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// logger records one line per request.
func (s *Server) logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		if strings.HasPrefix(r.URL.Path, "/static/") {
			return
		}
		s.Log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
			"duration_ms", time.Since(started).Milliseconds(), "ip", clientIP(r))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// session resolves the session cookie and enforces auth/setup redirects.
func (s *Server) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		isPublic := isPublicPath(path)

		// First run: no account exists yet, send everyone to the setup wizard.
		if !strings.HasPrefix(path, "/static") && path != "/healthz" && path != "/favicon.ico" && path != "/favicon.svg" {
			count, err := s.Store.CountUsers(r.Context())
			if err == nil && count == 0 && path != "/setup" {
				http.Redirect(w, r, "/setup", http.StatusSeeOther)
				return
			}
			if err == nil && count > 0 && path == "/setup" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}

		var (
			sess *store.Session
			user *store.User
		)
		if cookie, err := r.Cookie(sessionCookie); err == nil && cookie.Value != "" {
			sess, user, _ = s.Store.SessionByToken(r.Context(), crypt.HashToken(cookie.Value))
		}

		ctx := r.Context()
		if user != nil {
			ctx = context.WithValue(ctx, ctxUser, user)
			ctx = context.WithValue(ctx, ctxSession, sess)
			ctx = context.WithValue(ctx, ctxCSRF, sess.CSRFToken)
			_ = s.Store.TouchSession(ctx, sess.ID, sess.LastSeenAt)

			if path == "/login" || path == "/setup" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		} else if !isPublic {
			if wantsJSON(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// isPublicPath lists the routes reachable without a session.
func isPublicPath(path string) bool {
	switch {
	case path == "/login", path == "/logout", path == "/setup", path == "/healthz",
		path == "/favicon.ico", path == "/favicon.svg", path == "/mcp":
		return true
	case strings.HasPrefix(path, "/static/"):
		return true
	case strings.HasPrefix(path, "/api/webhooks/"):
		return true
	case strings.HasPrefix(path, "/api/v1/"):
		return true
	}
	return false
}

// csrf rejects state-changing requests without the session's token.
func (s *Server) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Guest token for the login and setup forms (double submit cookie).
		guestToken := ""
		if cookie, err := r.Cookie(csrfCookie); err == nil {
			guestToken = cookie.Value
		}
		if guestToken == "" {
			guestToken = crypt.RandomToken(24)
			http.SetCookie(w, &http.Cookie{
				Name:     csrfCookie,
				Value:    guestToken,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
				Secure:   s.Cfg.SecureCookies,
				MaxAge:   60 * 60 * 24 * 7,
			})
		}

		ctx := r.Context()
		if csrfFrom(ctx) == "" {
			ctx = context.WithValue(ctx, ctxCSRF, guestToken)
		}

		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Token-authenticated API and MCP paths carry their own credentials.
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		presented := r.Header.Get("X-CSRF-Token")
		if presented == "" {
			_ = r.ParseForm()
			presented = r.PostFormValue("_csrf")
		}

		expected := csrfFrom(ctx)
		if sess, ok := sessionFrom(ctx); ok {
			expected = sess.CSRFToken
		}

		if presented == "" || expected == "" || !constantTimeEqual(presented, expected) {
			s.Log.Warn("csrf rejected", "path", r.URL.Path, "ip", clientIP(r))
			http.Error(w, "invalid or missing CSRF token", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// --- flashes ---------------------------------------------------------------

// flash appends a message for the next rendered page.
func (s *Server) flash(w http.ResponseWriter, r *http.Request, kind, message string) {
	var messages []Flash
	if cookie, err := r.Cookie(flashCookie); err == nil && cookie.Value != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(cookie.Value); err == nil {
			_ = json.Unmarshal(raw, &messages)
		}
	}
	messages = append(messages, Flash{Kind: kind, Message: message})
	if len(messages) > 3 {
		messages = messages[len(messages)-3:]
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookie,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SecureCookies,
		MaxAge:   60,
	})
}

// takeFlash reads and clears the queued messages.
func (s *Server) takeFlash(r *http.Request) []Flash {
	cookie, err := r.Cookie(flashCookie)
	if err != nil || cookie.Value == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil
	}
	var messages []Flash
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil
	}
	return messages
}

// --- authorisation ---------------------------------------------------------

// requireUser returns the signed-in user or writes a redirect.
func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	user, ok := userFrom(r.Context())
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return nil, false
	}
	return user, true
}

// requireWrite ensures the user may change sync data.
func (s *Server) requireWrite(w http.ResponseWriter, r *http.Request, user *store.User) bool {
	if user.Role.CanWrite() {
		return true
	}
	s.forbidden(w, r, "Your role does not allow this action.")
	return false
}

// requireAdmin ensures the user may administer the instance.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request, user *store.User) bool {
	if user.Role.IsAdmin() {
		return true
	}
	s.forbidden(w, r, "Only administrators can open this page.")
	return false
}

func (s *Server) forbidden(w http.ResponseWriter, r *http.Request, message string) {
	s.render(w, r, http.StatusForbidden, "error.html", &errorPage{
		basePage: s.page(r, "Forbidden", ""),
		Code:     403,
		Message:  message,
	})
}

// audit records an action performed by the signed-in user.
func (s *Server) audit(r *http.Request, action, entityType, entityID, summary string) {
	user, ok := userFrom(r.Context())
	entry := &store.AuditEntry{
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Summary:    summary,
		IP:         clientIP(r),
		UserAgent:  r.UserAgent(),
		CreatedAt:  time.Now(),
	}
	if ok && user != nil {
		entry.UserID = user.ID
		entry.Actor = user.Email
	} else {
		entry.Actor = "anonymous"
	}
	if err := s.Store.Audit(r.Context(), entry); err != nil {
		s.Log.Warn("audit", "error", err)
	}
}
