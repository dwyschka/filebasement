package web

import (
	"context"
	"net/http"
	"strconv"

	"github.com/filebasement/filebasement/internal/crypt"
	"github.com/filebasement/filebasement/internal/store"
)

type authPage struct {
	basePage
	Error string
	Email string
	Name  string
	Mode  string // login | setup
}

func (p *authPage) Base() *basePage { return &p.basePage }

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	count, _ := s.Store.CountUsers(r.Context())
	if count == 0 {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.renderAuth(w, r, http.StatusOK, "login.html", &authPage{
		basePage: s.page(r, "Sign in", ""),
		Mode:     "login",
	})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderAuth(w, r, http.StatusBadRequest, "login.html", &authPage{basePage: s.page(r, "Sign in", ""), Mode: "login", Error: "Malformed request."})
		return
	}
	email := trimmed(r.PostForm, "email")
	password := r.PostFormValue("password")

	fail := func(message string) {
		s.audit(r, "auth.login_failed", "user", email, "Failed sign-in for "+email)
		s.renderAuth(w, r, http.StatusUnauthorized, "login.html", &authPage{
			basePage: s.page(r, "Sign in", ""),
			Mode:     "login",
			Error:    message,
			Email:    email,
		})
	}

	user, err := s.Store.UserByEmail(r.Context(), email)
	if err != nil || !store.CheckPassword(user.PasswordHash, password) {
		fail("Those credentials do not match our records.")
		return
	}
	if !user.IsActive {
		fail("This account is disabled. Ask an administrator to re-enable it.")
		return
	}

	if err := s.startSession(w, r, user); err != nil {
		fail("Could not start a session, please try again.")
		return
	}
	_ = s.Store.TouchLogin(r.Context(), user.ID)

	r = r.WithContext(withUser(r.Context(), user))
	s.audit(r, "auth.login", "user", itoa64(user.ID), user.Name+" signed in")
	s.redirect(w, r, "/", "success", "")
}

// startSession creates the session row and sets the cookie.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user *store.User) error {
	token := crypt.RandomToken(32)
	csrf := crypt.RandomToken(24)
	sess, err := s.Store.CreateSession(r.Context(), user.ID, crypt.HashToken(token), csrf,
		clientIP(r), r.UserAgent(), s.Cfg.SessionTTL)
	if err != nil {
		return err
	}
	_ = sess
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SecureCookies,
		Expires:  sess.ExpiresAt,
	})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil && cookie.Value != "" {
		_ = s.Store.DeleteSession(r.Context(), crypt.HashToken(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	s.audit(r, "auth.logout", "user", "", "Signed out")
	s.redirect(w, r, "/login", "info", "You are signed out.")
}

func (s *Server) setupForm(w http.ResponseWriter, r *http.Request) {
	s.renderAuth(w, r, http.StatusOK, "setup.html", &authPage{
		basePage: s.page(r, "Create the administrator", ""),
		Mode:     "setup",
	})
}

func (s *Server) setupSubmit(w http.ResponseWriter, r *http.Request) {
	if count, _ := s.Store.CountUsers(r.Context()); count > 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	_ = r.ParseForm()
	name := trimmed(r.PostForm, "name")
	email := trimmed(r.PostForm, "email")
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")

	render := func(status int, message string) {
		s.renderAuth(w, r, status, "setup.html", &authPage{
			basePage: s.page(r, "Create the administrator", ""),
			Mode:     "setup",
			Error:    message,
			Email:    email,
			Name:     name,
		})
	}

	switch {
	case name == "" || email == "":
		render(http.StatusBadRequest, "Name and email are required.")
		return
	case len(password) < 8:
		render(http.StatusBadRequest, "Choose a password of at least 8 characters.")
		return
	case password != confirm:
		render(http.StatusBadRequest, "The two passwords differ.")
		return
	}

	user, err := s.Store.CreateUser(r.Context(), name, email, password, store.RoleAdmin)
	if err != nil {
		render(http.StatusBadRequest, "Could not create the account: "+err.Error())
		return
	}
	if err := s.startSession(w, r, user); err != nil {
		render(http.StatusInternalServerError, "Account created, but signing in failed. Go to the login page.")
		return
	}
	r = r.WithContext(withUser(r.Context(), user))
	s.audit(r, "auth.setup", "user", itoa64(user.ID), "Created the first administrator "+email)
	s.redirect(w, r, "/", "success", "Welcome to "+s.Cfg.AppName+".")
}

// --- settings --------------------------------------------------------------

type profilePage struct {
	basePage
	ActiveSessions int
}

func (p *profilePage) Base() *basePage { return &p.basePage }

func (s *Server) profileIndex(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	sessions, _ := s.Store.CountSessions(r.Context(), user.ID)
	s.render(w, r, http.StatusOK, "settings_profile.html", &profilePage{
		basePage:       s.page(r, "Settings", "settings"),
		ActiveSessions: sessions,
	})
}

func (s *Server) profileSave(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	_ = r.ParseForm()
	name := trimmed(r.PostForm, "name")
	email := trimmed(r.PostForm, "email")
	if name == "" || email == "" {
		s.redirect(w, r, "/settings/profile", "error", "Name and email are required.")
		return
	}
	if err := s.Store.UpdateUser(r.Context(), user.ID, name, email, user.Role, user.IsActive, ""); err != nil {
		s.redirect(w, r, "/settings/profile", "error", "Could not save the profile: "+err.Error())
		return
	}
	s.audit(r, "user.profile_update", "user", itoa64(user.ID), "Updated own profile")
	s.redirect(w, r, "/settings/profile", "success", "Profile saved.")
}

func (s *Server) passwordSave(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	_ = r.ParseForm()
	current := r.PostFormValue("current_password")
	next := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")

	if !store.CheckPassword(user.PasswordHash, current) {
		s.redirect(w, r, "/settings/profile", "error", "The current password is not correct.")
		return
	}
	if len(next) < 8 {
		s.redirect(w, r, "/settings/profile", "error", "Choose a password of at least 8 characters.")
		return
	}
	if next != confirm {
		s.redirect(w, r, "/settings/profile", "error", "The two passwords differ.")
		return
	}
	if err := s.Store.SetUserPassword(r.Context(), user.ID, next); err != nil {
		s.redirect(w, r, "/settings/profile", "error", "Could not change the password: "+err.Error())
		return
	}
	// Keep the current browser signed in, drop every other session.
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		_ = s.Store.DeleteOtherSessions(r.Context(), user.ID, crypt.HashToken(cookie.Value))
	}
	s.audit(r, "user.password_change", "user", itoa64(user.ID), "Changed own password")
	s.redirect(w, r, "/settings/profile", "success", "Password updated.")
}

// helpers ------------------------------------------------------------------

// withUser re-attaches a user to the request context after signing in.
func withUser(ctx context.Context, user *store.User) context.Context {
	return context.WithValue(ctx, ctxUser, user)
}

// itoa64 formats an id for audit rows.
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
