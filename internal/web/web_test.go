package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dwyschka/filebasement/internal/config"
	"github.com/dwyschka/filebasement/internal/crypt"
	"github.com/dwyschka/filebasement/internal/engine"
	"github.com/dwyschka/filebasement/internal/store"
)

type testApp struct {
	server *httptest.Server
	store  *store.Store
	client *http.Client
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("DB_PATH", filepath.Join(dir, "test.sqlite"))
	t.Setenv("APP_NAME", "Filebasement")
	t.Setenv("ADMIN_EMAIL", "")
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("APP_KEY", "")
	t.Setenv("SCHEDULER_ENABLED", "false")

	cfg, err := config.Load("test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	box, err := crypt.New(cfg.AppKey)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, cfg, box, logger)
	srv := httptest.NewServer(New(cfg, st, eng, box, logger).Handler())
	t.Cleanup(srv.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{
		server: srv,
		store:  st,
		client: &http.Client{
			Jar: jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

var csrfPattern = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

func (a *testApp) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	resp, err := a.client.Get(a.server.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func (a *testApp) csrfFrom(t *testing.T, path string) string {
	t.Helper()
	_, body := a.get(t, path)
	match := csrfPattern.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("no csrf token on %s", path)
	}
	return match[1]
}

func (a *testApp) post(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := a.client.PostForm(a.server.URL+path, form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// signIn creates an account in the store and signs in through the form.
func (a *testApp) signIn(t *testing.T, email, password string) {
	t.Helper()
	token := a.csrfFrom(t, "/login")
	resp, body := a.post(t, "/login", url.Values{
		"_csrf": {token}, "email": {email}, "password": {password},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status = %d, body: %s", resp.StatusCode, body)
	}
}

func TestSetupWizardCreatesFirstAdmin(t *testing.T) {
	app := newTestApp(t)

	resp, _ := app.get(t, "/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("anonymous root = %d %q, want a redirect to /setup", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, body := app.get(t, "/setup")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Create the administrator") {
		t.Fatalf("setup page = %d", resp.StatusCode)
	}

	token := app.csrfFrom(t, "/setup")
	resp, body = app.post(t, "/setup", url.Values{
		"_csrf":            {token},
		"name":             {"Alice"},
		"email":            {"alice@example.com"},
		"password":         {"password123"},
		"password_confirm": {"password123"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup submit = %d, body: %s", resp.StatusCode, body)
	}

	resp, body = app.get(t, "/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard after setup = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Dashboard") || !strings.Contains(body, "Alice") {
		t.Error("dashboard does not show the signed-in user")
	}
	if strings.Contains(body, "Sign in") {
		t.Error("dashboard rendered the login screen")
	}

	users, err := app.store.ListUsers(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users = %d (%v)", len(users), err)
	}
	if !users[0].Role.IsAdmin() {
		t.Error("the first account must be an administrator")
	}
}

func TestSetupRejectsMismatchedPasswords(t *testing.T) {
	app := newTestApp(t)
	token := app.csrfFrom(t, "/setup")
	resp, body := app.post(t, "/setup", url.Values{
		"_csrf": {token}, "name": {"A"}, "email": {"a@example.com"},
		"password": {"password123"}, "password_confirm": {"different1"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(body, "passwords differ") {
		t.Error("no error message shown")
	}
	if count, _ := app.store.CountUsers(context.Background()); count != 0 {
		t.Error("an account was created despite the error")
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	app := newTestApp(t)
	if _, err := app.store.CreateUser(context.Background(), "Alice", "alice@example.com", "password123", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	token := app.csrfFrom(t, "/login")
	resp, body := app.post(t, "/login", url.Values{
		"_csrf": {token}, "email": {"alice@example.com"}, "password": {"nope"},
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if !strings.Contains(body, "do not match") {
		t.Error("no failure message shown")
	}

	// The failed attempt is audited.
	entries, _, err := app.store.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 || entries[0].Action != "auth.login_failed" {
		t.Errorf("failed sign-in was not audited: %+v", entries)
	}
}

func TestCSRFIsEnforced(t *testing.T) {
	app := newTestApp(t)
	if _, err := app.store.CreateUser(context.Background(), "Alice", "alice@example.com", "password123", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	app.signIn(t, "alice@example.com", "password123")

	resp, body := app.post(t, "/jobs", url.Values{"name": {"sneaky"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if !strings.Contains(body, "CSRF") {
		t.Error("no csrf message")
	}

	// The same post with the token is accepted.
	token := app.csrfFrom(t, "/jobs/new")
	resp, body = app.post(t, "/jobs", url.Values{
		"_csrf": {token}, "name": {"Local copy"}, "source_type": {"local"},
		"source_path": {"/tmp/a"}, "destination_type": {"local"}, "destination_path": {"/tmp/b"},
		"archive": {"1"}, "enabled": {"1"},
		"notification_trigger": {"failure"}, "notification_selection": {"all"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create = %d, body: %s", resp.StatusCode, body)
	}
}

func TestViewerCannotWrite(t *testing.T) {
	app := newTestApp(t)
	ctx := context.Background()
	if _, err := app.store.CreateUser(ctx, "Admin", "admin@example.com", "password123", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.CreateUser(ctx, "Vera", "vera@example.com", "password123", store.RoleViewer); err != nil {
		t.Fatal(err)
	}
	app.signIn(t, "vera@example.com", "password123")

	// Read pages are fine.
	resp, _ := app.get(t, "/jobs")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("viewer jobs page = %d", resp.StatusCode)
	}

	// The new-job form and any write are refused.
	resp, body := app.get(t, "/jobs/new")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer new form = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "does not allow") {
		t.Error("no explanation for the refused action")
	}

	token := app.csrfFrom(t, "/settings/profile")
	resp, _ = app.post(t, "/jobs", url.Values{
		"_csrf": {token}, "name": {"Nope"}, "source_type": {"local"},
		"source_path": {"/a"}, "destination_type": {"local"}, "destination_path": {"/b"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer create = %d, want 403", resp.StatusCode)
	}

	// Admin-only configuration pages are refused too.
	resp, _ = app.get(t, "/configuration/users")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer users page = %d, want 403", resp.StatusCode)
	}
}

func TestPagesRender(t *testing.T) {
	app := newTestApp(t)
	ctx := context.Background()
	if _, err := app.store.CreateUser(ctx, "Admin", "admin@example.com", "password123", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	srv, err := app.store.CreateRemote(ctx, store.RemoteInput{
		Name: "vps", Host: "10.0.0.1", Port: 22, Username: "backup", AuthType: "key",
		PrivateKey: "sealed-value", Path: "/srv",
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err := app.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name: "Web to NAS", SourceType: "remote", SourceRemoteID: srv.ID, SourcePath: "/var/www/",
		DestinationType: "local", DestinationPath: "/mnt/backup/", Enabled: true,
		Archive: true, NotificationTrigger: "failure", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.CreateSchedule(ctx, job.ID, "Nightly", "0 3 * * *", true, 0); err != nil {
		t.Fatal(err)
	}
	channel, err := app.store.CreateChannel(ctx, "Slack", "slack", `{"url":"https://hooks.example"}`, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = channel
	if _, err := app.store.CreateWebhook(ctx, "Ops", "https://example.com/hook", "secret", []string{"run.failed"}, true); err != nil {
		t.Fatal(err)
	}
	run, err := app.store.CreateRun(ctx, job.ID, 0, store.TriggerManual, store.RunQueued, false, 0, "Admin", "rsync --archive")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.FinishRun(ctx, run.ID, store.RunStats{Status: store.RunSuccess, Log: "sent 12 bytes\nNumber of regular files transferred: 2"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.store.GenerateAPIToken(ctx, 1, "CI", run.FinishedAt); err != nil {
		t.Fatal(err)
	}

	app.signIn(t, "admin@example.com", "password123")

	// Every page of the signed-in shell must render.
	pages := []string{
		"/", "/jobs", "/jobs/new", "/jobs/" + itoa(job.ID), "/jobs/" + itoa(job.ID) + "/edit",
		"/runs", "/runs/" + itoa(run.ID), "/remotes", "/remotes/" + itoa(srv.ID) + "/edit",
		"/configuration/users", "/configuration/notifications", "/configuration/webhooks",
		"/configuration/tokens", "/configuration/application", "/configuration/audit",
		"/settings/profile",
	}
	for _, path := range pages {
		resp, body := app.get(t, path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d", path, resp.StatusCode)
			continue
		}
		if !strings.Contains(body, "</html>") {
			t.Errorf("GET %s returned an incomplete page", path)
		}
		if strings.Contains(body, "template error") {
			t.Errorf("GET %s rendered a template error", path)
		}
	}

	// Spot-check the content of important pages.
	_, body := app.get(t, "/jobs")
	for _, want := range []string{"Web to NAS", "vps:/var/www/", "/mnt/backup/"} {
		if !strings.Contains(body, want) {
			t.Errorf("jobs page is missing %q", want)
		}
	}

	_, body = app.get(t, "/jobs/"+itoa(job.ID))
	for _, want := range []string{"vps:/var/www/", "Nightly", "0 3 * * *", "/api/webhooks/", "Schedules"} {
		if !strings.Contains(body, want) {
			t.Errorf("job page is missing %q", want)
		}
	}

	_, body = app.get(t, "/runs/"+itoa(run.ID))
	if !strings.Contains(body, "Number of regular files transferred") {
		t.Error("run page does not show the log")
	}

	_, body = app.get(t, "/configuration/audit")
	if !strings.Contains(body, "auth.login") {
		t.Error("audit page does not show the sign-in")
	}

	_, body = app.get(t, "/")
	if !strings.Contains(body, "Success rate") {
		t.Error("dashboard is missing the statistics")
	}

	// Icons must carry the .icon class, otherwise they render unsized.
	if !strings.Contains(body, `<svg class="icon"`) {
		t.Error("icons are rendered without the icon class")
	}

	// The configuration section is one sidebar entry with tabs on its pages.
	if !strings.Contains(body, `href="/configuration/application"`) {
		t.Error("sidebar does not link the configuration section")
	}
	_, body = app.get(t, "/configuration/users")
	if !strings.Contains(body, `class="tabs"`) {
		t.Error("configuration pages are missing the tab bar")
	}
	if !strings.Contains(body, `class="tab active" href="/configuration/users"`) {
		t.Error("the active configuration tab is not marked")
	}
	for _, href := range []string{"/configuration/webhooks", "/configuration/audit", "/configuration/tokens"} {
		if !strings.Contains(body, `href="`+href+`"`) {
			t.Errorf("configuration tabs are missing %s", href)
		}
	}
}

func TestAPITokenFlow(t *testing.T) {
	app := newTestApp(t)
	ctx := context.Background()
	admin, err := app.store.CreateUser(ctx, "Admin", "admin@example.com", "password123", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	job, err := app.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name: "Local", SourceType: "local", SourcePath: "/a", DestinationType: "local",
		DestinationPath: "/b", Enabled: true, NotificationTrigger: "never", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := app.store.GenerateAPIToken(ctx, admin.ID, "CI", timeZero())
	if err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, app.server.URL+"/api/v1/jobs", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := app.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("api jobs = %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Local") {
		t.Error("api did not return the job")
	}

	// Without a token the endpoint refuses.
	resp2, err := app.client.Get(app.server.URL + "/api/v1/jobs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous api = %d, want 401", resp2.StatusCode)
	}

	// The webhook token triggers a run even without a session.
	job, err = app.store.SyncJobByID(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodPost, app.server.URL+"/api/webhooks/"+job.WebhookToken, strings.NewReader(`{"dry_run":true}`))
	req.Header.Set("Content-Type", "application/json")
	resp3, err := app.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook = %d", resp3.StatusCode)
	}

	// An unknown token is a 404.
	req, _ = http.NewRequest(http.MethodPost, app.server.URL+"/api/webhooks/unknown", nil)
	resp4, err := app.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp4.Body.Close()
	if resp4.StatusCode != http.StatusNotFound {
		t.Errorf("bogus webhook = %d, want 404", resp4.StatusCode)
	}
}

// itoa and timeZero keep the test bodies readable.
func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func timeZero() time.Time { return time.Time{} }

func TestHealthz(t *testing.T) {
	app := newTestApp(t)
	resp, body := app.get(t, "/healthz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "ok") {
		t.Errorf("healthz body = %q", body)
	}
}

func TestStaticAssetsAreServed(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/static/app.css", "/static/app.js"} {
		resp, body := app.get(t, path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d", path, resp.StatusCode)
			continue
		}
		if len(body) < 100 {
			t.Errorf("GET %s returned %d bytes", path, len(body))
		}
	}
	if _, err := os.Stat("static/app.css"); err != nil {
		t.Fatalf("css missing on disk: %v", err)
	}
}

func TestJobPostScriptRoundTrip(t *testing.T) {
	app := newTestApp(t)
	ctx := context.Background()
	if _, err := app.store.CreateUser(ctx, "Admin", "admin@example.com", "password123", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	app.signIn(t, "admin@example.com", "password123")

	token := app.csrfFrom(t, "/jobs/new")
	script := "restic backup \"$FB_DESTINATION_PATH\"\ncurl -fsS https://hc.example.com/ping/abc"
	resp, body := app.post(t, "/jobs", url.Values{
		"_csrf":                {token},
		"name":                 {"Mirror with hook"},
		"source_type":          {"local"},
		"source_path":          {"/srv/source"},
		"destination_type":     {"local"},
		"destination_path":     {"/srv/backup"},
		"enabled":              {"1"},
		"archive":              {"1"},
		"post_script":          {script},
		"post_script_when":     {"always"},
		"notification_trigger": {"failure"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create = %d, want a redirect", resp.StatusCode)
	}

	jobs, err := app.store.ListSyncJobs(ctx, store.JobFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("got %d jobs, want 1", len(jobs))
	}
	job := jobs[0]
	if job.PostScript != script {
		t.Errorf("post script = %q, want %q", job.PostScript, script)
	}
	if job.PostScriptWhen != "always" {
		t.Errorf("post script when = %q, want always", job.PostScriptWhen)
	}

	// The detail page and the edit form show it again.
	_, body = app.get(t, "/jobs/"+itoa(job.ID))
	for _, want := range []string{"After the sync", "restic backup"} {
		if !strings.Contains(body, want) {
			t.Errorf("job page is missing %q", want)
		}
	}
	_, body = app.get(t, "/jobs/"+itoa(job.ID)+"/edit")
	if !strings.Contains(body, "hc.example.com/ping/abc") {
		t.Error("the edit form does not show the stored script")
	}
	if !strings.Contains(body, `value="always" selected`) {
		t.Error("the edit form does not preselect the script trigger")
	}

	// An unknown trigger falls back to the default instead of being stored.
	token = app.csrfFrom(t, "/jobs/"+itoa(job.ID)+"/edit")
	if resp, _ := app.post(t, "/jobs/"+itoa(job.ID), url.Values{
		"_csrf":                {token},
		"name":                 {"Mirror with hook"},
		"source_type":          {"local"},
		"source_path":          {"/srv/source"},
		"destination_type":     {"local"},
		"destination_path":     {"/srv/backup"},
		"enabled":              {"1"},
		"post_script_when":     {"whenever"},
		"notification_trigger": {"failure"},
	}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update = %d, want a redirect", resp.StatusCode)
	}
	updated, err := app.store.SyncJobByID(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.PostScriptWhen != "success" {
		t.Errorf("post script when = %q, want the fallback success", updated.PostScriptWhen)
	}
	if updated.PostScript != "" {
		t.Errorf("the script was not cleared: %q", updated.PostScript)
	}
}
