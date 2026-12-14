package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/filebasement/filebasement/internal/mcp"
	"github.com/filebasement/filebasement/internal/store"
)

// --- users -----------------------------------------------------------------

type usersPage struct {
	basePage
	Users   []*store.User
	Roles   []store.Role
	NewUser *store.User
}

func (p *usersPage) Base() *basePage { return &p.basePage }

func (s *Server) usersIndex(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, user) {
		return
	}
	users, err := s.Store.ListUsers(r.Context())
	if err != nil {
		s.Log.Error("list users", "error", err)
	}
	s.render(w, r, http.StatusOK, "users_index.html", &usersPage{
		basePage: s.configPage(r, "Users", "users"),
		Users:    users,
		Roles:    store.Roles,
	})
}

func (s *Server) userCreate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, user) {
		return
	}
	_ = r.ParseForm()
	name := trimmed(r.PostForm, "name")
	email := trimmed(r.PostForm, "email")
	password := r.PostFormValue("password")
	role, valid := store.ParseRole(trimmed(r.PostForm, "role"))
	if !valid {
		role = store.RoleViewer
	}
	switch {
	case name == "" || email == "":
		s.redirect(w, r, "/configuration/users", "error", "Name and email are required.")
		return
	case len(password) < 8:
		s.redirect(w, r, "/configuration/users", "error", "The password needs at least 8 characters.")
		return
	}
	created, err := s.Store.CreateUser(r.Context(), name, email, password, role)
	if err != nil {
		s.redirect(w, r, "/configuration/users", "error", "Could not create the user: "+err.Error())
		return
	}
	s.audit(r, "user.create", "user", itoa64(created.ID), "Created user "+created.Email+" ("+string(role)+")")
	s.redirect(w, r, "/configuration/users", "success", "User \""+created.Name+"\" created.")
}

func (s *Server) userUpdate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	target, err := s.Store.UserByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.redirect(w, r, "/configuration/users", "error", "This user does not exist.")
		return
	}
	_ = r.ParseForm()
	name := trimmed(r.PostForm, "name")
	email := trimmed(r.PostForm, "email")
	role, valid := store.ParseRole(trimmed(r.PostForm, "role"))
	if !valid {
		role = target.Role
	}
	active := boolField(r.PostForm, "is_active")
	password := r.PostFormValue("password")

	if target.Role.IsAdmin() && (!role.IsAdmin() || !active) {
		if admins, _ := s.Store.CountAdmins(r.Context()); admins <= 1 {
			s.redirect(w, r, "/configuration/users", "error", "This is the last active administrator; keep the role and the account enabled.")
			return
		}
	}
	if err := s.Store.UpdateUser(r.Context(), target.ID, name, email, role, active, password); err != nil {
		s.redirect(w, r, "/configuration/users", "error", "Could not save the user: "+err.Error())
		return
	}
	if password != "" {
		_ = s.Store.DeleteOtherSessions(r.Context(), target.ID, "")
	}
	state := "disabled"
	if active {
		state = "enabled"
	}
	s.audit(r, "user.update", "user", itoa64(target.ID), "Updated user "+email+" ("+string(role)+", "+state+")")
	s.redirect(w, r, "/configuration/users", "success", "User saved.")
}

func (s *Server) userDelete(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	target, err := s.Store.UserByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.redirect(w, r, "/configuration/users", "error", "This user does not exist.")
		return
	}
	if target.ID == actor.ID {
		s.redirect(w, r, "/configuration/users", "error", "You cannot delete your own account.")
		return
	}
	if err := s.Store.DeleteUser(r.Context(), target.ID); err != nil {
		s.redirect(w, r, "/configuration/users", "error", "Could not delete the user: "+err.Error())
		return
	}
	s.audit(r, "user.delete", "user", itoa64(target.ID), "Deleted user "+target.Email)
	s.redirect(w, r, "/configuration/users", "success", "User deleted.")
}

// --- notification channels -------------------------------------------------

type channelsPage struct {
	basePage
	Channels []*store.NotificationChannel
	Types    []struct{ Value, Label string }
	Usage    map[int64]int
	Editing  *channelView
}

// channelView is the form representation of a channel with decrypted-safe
// display values.
type channelView struct {
	ID        int64
	Name      string
	Type      string
	URL       string
	ChatID    string
	Recipient string
	Priority  int
	HasSecret bool
	Enabled   bool
}

func (p *channelsPage) Base() *basePage { return &p.basePage }

func (s *Server) channelsIndex(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, user) {
		return
	}
	channels, err := s.Store.ListChannels(r.Context())
	if err != nil {
		s.Log.Error("list channels", "error", err)
	}
	usage := map[int64]int{}
	views := make([]*channelView, 0, len(channels))
	for _, ch := range channels {
		n, _ := s.Store.ChannelUsage(r.Context(), ch.ID)
		usage[ch.ID] = n
		views = append(views, &channelView{
			ID: ch.ID, Name: ch.Name, Type: ch.Type, URL: ch.Config.URL,
			ChatID: ch.Config.ChatID, Recipient: ch.Config.Recipient,
			Priority: ch.Config.Priority, HasSecret: ch.Config.Secret != "",
			Enabled: ch.Enabled,
		})
	}

	s.render(w, r, http.StatusOK, "channels_index.html", &channelsPage{
		basePage: s.configPage(r, "Notifications", "notifications"),
		Channels: channels,
		Types:    store.ChannelTypes,
		Usage:    usage,
	})
}

// channelSave handles both create and update (when the path has an id).
func (s *Server) channelSave(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	_ = r.ParseForm()

	idStr := r.PathValue("id")
	var existing *store.NotificationChannel
	if idStr != "" {
		id, _ := strconv.ParseInt(idStr, 10, 64)
		var err error
		existing, err = s.Store.ChannelByID(r.Context(), id)
		if err != nil {
			s.redirect(w, r, "/configuration/notifications", "error", "This channel does not exist.")
			return
		}
	}

	name := trimmed(r.PostForm, "name")
	kind := defaultString(trimmed(r.PostForm, "type"), "webhook")
	if name == "" {
		s.redirect(w, r, "/configuration/notifications", "error", "A name is required.")
		return
	}

	cfg := store.ChannelConfig{
		URL:       trimmed(r.PostForm, "url"),
		ChatID:    trimmed(r.PostForm, "chat_id"),
		Recipient: trimmed(r.PostForm, "recipient"),
		Priority:  intParam(r.PostForm, "priority", 0),
	}
	if existing != nil && existing.Type == kind {
		cfg.Secret = existing.Config.Secret
	}
	if raw := strings.TrimSpace(r.PostFormValue("secret")); raw != "" {
		sealed, err := s.Box.Seal(raw)
		if err != nil {
			s.redirect(w, r, "/configuration/notifications", "error", "Could not encrypt the credential.")
			return
		}
		cfg.Secret = sealed
	}
	if boolField(r.PostForm, "clear_secret") {
		cfg.Secret = ""
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		s.redirect(w, r, "/configuration/notifications", "error", "Could not encode the channel.")
		return
	}
	enabled := boolField(r.PostForm, "enabled")

	if existing == nil {
		created, err := s.Store.CreateChannel(r.Context(), name, kind, string(raw), enabled)
		if err != nil {
			s.redirect(w, r, "/configuration/notifications", "error", "Could not save the channel: "+err.Error())
			return
		}
		s.audit(r, "channel.create", "channel", itoa64(created.ID), "Created "+kind+" channel "+name)
		s.redirect(w, r, "/configuration/notifications", "success", "Notification channel created.")
		return
	}
	if err := s.Store.UpdateChannel(r.Context(), existing.ID, name, kind, string(raw), enabled); err != nil {
		s.redirect(w, r, "/configuration/notifications", "error", "Could not save the channel: "+err.Error())
		return
	}
	s.audit(r, "channel.update", "channel", itoa64(existing.ID), "Updated "+kind+" channel "+name)
	s.redirect(w, r, "/configuration/notifications", "success", "Notification channel saved.")
}

func (s *Server) channelDelete(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	id := pathID(r, "id")
	ch, err := s.Store.ChannelByID(r.Context(), id)
	if err != nil {
		s.redirect(w, r, "/configuration/notifications", "error", "This channel does not exist.")
		return
	}
	if err := s.Store.DeleteChannel(r.Context(), id); err != nil {
		s.redirect(w, r, "/configuration/notifications", "error", "Could not delete the channel.")
		return
	}
	s.audit(r, "channel.delete", "channel", itoa64(id), "Deleted channel "+ch.Name)
	s.redirect(w, r, "/configuration/notifications", "success", "Notification channel deleted.")
}

func (s *Server) channelTest(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	id := pathID(r, "id")
	ch, err := s.Store.ChannelByID(r.Context(), id)
	if err != nil {
		s.redirect(w, r, "/configuration/notifications", "error", "This channel does not exist.")
		return
	}
	subject := s.Cfg.AppName + ": test notification"
	body := "This is a test message sent from " + s.Cfg.AppName + " at " + time.Now().Format(time.RFC1123) + "."
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	if err := s.Engine.SendChannel(ctx, ch, subject, body); err != nil {
		s.audit(r, "channel.test", "channel", itoa64(id), "Test of "+ch.Name+" failed: "+err.Error())
		s.redirect(w, r, "/configuration/notifications", "error", "Test failed: "+err.Error())
		return
	}
	s.audit(r, "channel.test", "channel", itoa64(id), "Sent a test through "+ch.Name)
	s.redirect(w, r, "/configuration/notifications", "success", "Test message sent through "+ch.Name+".")
}

// --- webhooks --------------------------------------------------------------

type webhooksPage struct {
	basePage
	Webhooks []*store.Webhook
	Events   []struct{ Value, Label string }
}

func (p *webhooksPage) Base() *basePage { return &p.basePage }

func (s *Server) webhooksIndex(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	hooks, err := s.Store.ListWebhooks(r.Context())
	if err != nil {
		s.Log.Error("list webhooks", "error", err)
	}
	s.render(w, r, http.StatusOK, "webhooks_index.html", &webhooksPage{
		basePage: s.configPage(r, "Webhooks", "webhooks"),
		Webhooks: hooks,
		Events:   store.WebhookEvents,
	})
}

func (s *Server) webhookSave(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	_ = r.ParseForm()

	var existing *store.Webhook
	if idStr := r.PathValue("id"); idStr != "" {
		id, _ := strconv.ParseInt(idStr, 10, 64)
		var err error
		existing, err = s.Store.WebhookByID(r.Context(), id)
		if err != nil {
			s.redirect(w, r, "/configuration/webhooks", "error", "This webhook does not exist.")
			return
		}
	}

	name := trimmed(r.PostForm, "name")
	url := trimmed(r.PostForm, "url")
	events := r.PostForm["events"]
	enabled := boolField(r.PostForm, "enabled")
	secret := strings.TrimSpace(r.PostFormValue("secret"))

	if name == "" || url == "" {
		s.redirect(w, r, "/configuration/webhooks", "error", "A name and a URL are required.")
		return
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		s.redirect(w, r, "/configuration/webhooks", "error", "The URL must start with http:// or https://.")
		return
	}
	if len(events) == 0 {
		s.redirect(w, r, "/configuration/webhooks", "error", "Select at least one event.")
		return
	}
	if secret == "" && existing != nil {
		secret = existing.Secret
	}
	if secret == "clear" {
		secret = ""
	}

	if existing == nil {
		created, err := s.Store.CreateWebhook(r.Context(), name, url, secret, events, enabled)
		if err != nil {
			s.redirect(w, r, "/configuration/webhooks", "error", "Could not save the webhook: "+err.Error())
			return
		}
		s.audit(r, "webhook.create", "webhook", itoa64(created.ID), "Created webhook "+name+" → "+url)
		s.redirect(w, r, "/configuration/webhooks", "success", "Webhook created.")
		return
	}
	if err := s.Store.UpdateWebhook(r.Context(), existing.ID, name, url, secret, events, enabled); err != nil {
		s.redirect(w, r, "/configuration/webhooks", "error", "Could not save the webhook: "+err.Error())
		return
	}
	s.audit(r, "webhook.update", "webhook", itoa64(existing.ID), "Updated webhook "+name)
	s.redirect(w, r, "/configuration/webhooks", "success", "Webhook saved.")
}

func (s *Server) webhookDelete(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	id := pathID(r, "id")
	hook, err := s.Store.WebhookByID(r.Context(), id)
	if err != nil {
		s.redirect(w, r, "/configuration/webhooks", "error", "This webhook does not exist.")
		return
	}
	if err := s.Store.DeleteWebhook(r.Context(), id); err != nil {
		s.redirect(w, r, "/configuration/webhooks", "error", "Could not delete the webhook.")
		return
	}
	s.audit(r, "webhook.delete", "webhook", itoa64(id), "Deleted webhook "+hook.Name)
	s.redirect(w, r, "/configuration/webhooks", "success", "Webhook deleted.")
}

func (s *Server) webhookTest(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	hook, err := s.Store.WebhookByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.redirect(w, r, "/configuration/webhooks", "error", "This webhook does not exist.")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	if err := s.Engine.PostWebhookTest(ctx, hook); err != nil {
		s.audit(r, "webhook.test", "webhook", itoa64(hook.ID), "Test of "+hook.Name+" failed: "+err.Error())
		s.redirect(w, r, "/configuration/webhooks", "error", "Test failed: "+err.Error())
		return
	}
	s.audit(r, "webhook.test", "webhook", itoa64(hook.ID), "Sent a test event to "+hook.Name)
	s.redirect(w, r, "/configuration/webhooks", "success", "Test event delivered to "+hook.Name+".")
}

// --- api tokens ------------------------------------------------------------

type tokensPage struct {
	basePage
	Tokens   []*store.APIToken
	NewToken string
	// MCP documentation for the endpoint.
	MCPEnabled bool
	MCPURL     string
	MCPTools   []mcp.ToolSummary
}

// mcpDocs fills the Model Context Protocol card of the tokens page.
func (s *Server) mcpDocs(r *http.Request, p *tokensPage) *tokensPage {
	p.MCPEnabled = s.Cfg.MCPEnabled
	p.MCPURL = s.absoluteURL(r, "/mcp")
	if p.MCPEnabled {
		p.MCPTools = s.mcp.Summaries()
	}
	return p
}

func (p *tokensPage) Base() *basePage { return &p.basePage }

func (s *Server) tokensIndex(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	tokens, err := s.Store.ListAPITokens(r.Context())
	if err != nil {
		s.Log.Error("list tokens", "error", err)
	}
	s.render(w, r, http.StatusOK, "tokens_index.html", s.mcpDocs(r, &tokensPage{
		basePage: s.configPage(r, "API Tokens", "tokens"),
		Tokens:   tokens,
	}))
}

func (s *Server) tokenCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	_ = r.ParseForm()
	name := trimmed(r.PostForm, "name")
	if name == "" {
		s.redirect(w, r, "/configuration/tokens", "error", "Give the token a name.")
		return
	}
	expires := time.Time{}
	if days := intParam(r.PostForm, "expires_days", 0); days > 0 {
		expires = time.Now().AddDate(0, 0, days)
	}
	secret, tok, err := s.Store.GenerateAPIToken(r.Context(), actor.ID, name, expires)
	if err != nil {
		s.redirect(w, r, "/configuration/tokens", "error", "Could not create the token: "+err.Error())
		return
	}
	s.audit(r, "token.create", "api_token", itoa64(tok.ID), "Created API token "+name)

	tokens, _ := s.Store.ListAPITokens(r.Context())
	s.render(w, r, http.StatusOK, "tokens_index.html", s.mcpDocs(r, &tokensPage{
		basePage: s.configPage(r, "API Tokens", "tokens"),
		Tokens:   tokens,
		NewToken: secret,
	}))
}

func (s *Server) tokenDelete(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	id := pathID(r, "id")
	if err := s.Store.DeleteAPIToken(r.Context(), id); err != nil {
		s.redirect(w, r, "/configuration/tokens", "error", "Could not delete the token.")
		return
	}
	s.audit(r, "token.delete", "api_token", itoa64(id), "Deleted an API token")
	s.redirect(w, r, "/configuration/tokens", "success", "Token deleted.")
}

// --- application settings --------------------------------------------------

type applicationPage struct {
	basePage
	Settings    map[string]string
	SMTPPassSet bool
	DataDir     string
	DBPath      string
	Version     string
	RsyncBin    string
	Scheduler   bool
}

func (p *applicationPage) Base() *basePage { return &p.basePage }

func (s *Server) applicationIndex(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.Log.Error("load settings", "error", err)
	}
	s.render(w, r, http.StatusOK, "application_index.html", &applicationPage{
		basePage:    s.configPage(r, "Application", "application"),
		Settings:    settings,
		SMTPPassSet: settings["smtp_password"] != "",
		DataDir:     s.Cfg.DataDir,
		DBPath:      s.Cfg.DBPath,
		Version:     s.Cfg.Version,
		RsyncBin:    s.Cfg.RsyncBin,
		Scheduler:   s.Cfg.SchedulerEnabled,
	})
}

func (s *Server) applicationSave(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	_ = r.ParseForm()

	keys := []string{"smtp_host", "smtp_port", "smtp_username", "smtp_from", "smtp_tls", "runs_retention_days", "instance_note"}
	for _, key := range keys {
		if value, ok := r.PostForm[key]; ok {
			if err := s.Store.SetSetting(r.Context(), key, strings.TrimSpace(value[0])); err != nil {
				s.redirect(w, r, "/configuration/application", "error", "Could not save the settings.")
				return
			}
		}
	}
	if password := r.PostFormValue("smtp_password"); password != "" {
		sealed, err := s.Box.Seal(password)
		if err != nil {
			s.redirect(w, r, "/configuration/application", "error", "Could not encrypt the SMTP password.")
			return
		}
		_ = s.Store.SetSetting(r.Context(), "smtp_password", sealed)
	}
	if boolField(r.PostForm, "clear_smtp_password") {
		_ = s.Store.SetSetting(r.Context(), "smtp_password", "")
	}
	s.audit(r, "settings.update", "settings", "", "Updated the application settings")
	s.redirect(w, r, "/configuration/application", "success", "Settings saved.")
}

// --- audit -----------------------------------------------------------------

type auditPage struct {
	basePage
	Entries []*store.AuditEntry
	Actions []string
	Search  string
	Action  string
	Pager   *pagination
}

func (p *auditPage) Base() *basePage { return &p.basePage }

func (s *Server) auditIndex(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireUser(w, r)
	if !ok || !s.requireAdmin(w, r, actor) {
		return
	}
	query := r.URL.Query()
	search := query.Get("search")
	action := query.Get("action")
	page := intParam(query, "page", 1)
	perPage := 50

	entries, total, err := s.Store.ListAudit(r.Context(), store.AuditFilter{
		Search: search, Action: action, Limit: perPage, Offset: (page - 1) * perPage,
	})
	if err != nil {
		s.Log.Error("list audit", "error", err)
	}
	actions, _ := s.Store.AuditActions(r.Context())

	values := query
	values.Del("page")

	s.render(w, r, http.StatusOK, "audit_index.html", &auditPage{
		basePage: s.configPage(r, "Activity Log", "audit"),
		Entries:  entries,
		Actions:  actions,
		Search:   search,
		Action:   action,
		Pager:    newPagination(page, perPage, total, "/configuration/audit", values.Encode()),
	})
}
