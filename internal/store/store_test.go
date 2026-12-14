package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestMigrationsRunOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.sqlite")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), "A", "a@example.com", "password123", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Re-opening must not re-apply the schema.
	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer again.Close()
	count, err := again.CountUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("users after reopen = %d, want 1", count)
	}
}

func TestUsersAndRoles(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	admin, err := st.CreateUser(ctx, "Alice Admin", "Alice@Example.com", "password123", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if admin.Email != "alice@example.com" {
		t.Errorf("email not normalised: %q", admin.Email)
	}
	if !admin.Role.IsAdmin() || !admin.Role.CanWrite() {
		t.Error("admin should be able to administer and write")
	}
	if !CheckPassword(admin.PasswordHash, "password123") {
		t.Error("password hash does not verify")
	}
	if CheckPassword(admin.PasswordHash, "wrong") {
		t.Error("wrong password verified")
	}
	if admin.Initials() != "AA" {
		t.Errorf("initials = %q, want AA", admin.Initials())
	}

	viewer, err := st.CreateUser(ctx, "Vera", "vera@example.com", "password123", RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if viewer.Role.CanWrite() {
		t.Error("viewer must not write")
	}

	if err := st.SetUserPassword(ctx, viewer.ID, "newpassword1"); err != nil {
		t.Fatal(err)
	}
	refreshed, err := st.UserByID(ctx, viewer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(refreshed.PasswordHash, "newpassword1") {
		t.Error("password change did not take effect")
	}

	if _, err := st.UserByEmail(ctx, "nobody@example.com"); err != ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestLastAdminCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	admin, err := st.CreateUser(ctx, "Solo", "solo@example.com", "password123", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, admin.ID); err == nil {
		t.Fatal("deleting the last admin should fail")
	}
	if _, err := st.CreateUser(ctx, "Second", "second@example.com", "password123", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, admin.ID); err != nil {
		t.Fatalf("deleting one of two admins failed: %v", err)
	}
}

func TestSyncJobLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	user, err := st.CreateUser(ctx, "Op", "op@example.com", "password123", RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := st.CreateRemote(ctx, RemoteInput{
		Name: "vps", Host: "10.0.0.5", Port: 2222, Username: "backup",
		AuthType: "key", PrivateKey: "sealed", Path: "/srv", CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if remote.Address() != "backup@10.0.0.5:2222" {
		t.Errorf("address = %q", remote.Address())
	}

	job, err := st.CreateSyncJob(ctx, SyncJobInput{
		Name:                  "Web to NAS",
		SourceType:            "remote",
		SourceRemoteID:        remote.ID,
		SourcePath:            "/var/www/",
		DestinationType:       "local",
		DestinationPath:       "/mnt/backup/",
		Enabled:               true,
		Archive:               true,
		Compress:              true,
		ChannelIDs:            []int64{},
		NotificationTrigger:   "failure",
		NotificationSelection: "all",
		CreatedBy:             user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.SourceLabel() != "vps:/var/www/" {
		t.Errorf("source label = %q", job.SourceLabel())
	}
	if job.ModeLabel() != "pull" {
		t.Errorf("mode = %q", job.ModeLabel())
	}
	if job.WebhookToken == "" {
		t.Error("job has no webhook token")
	}

	list, err := st.ListSyncJobs(ctx, JobFilter{Search: "NAS"})
	if err != nil || len(list) != 1 {
		t.Fatalf("search returned %d jobs (%v)", len(list), err)
	}
	if list, _ = st.ListSyncJobs(ctx, JobFilter{Search: "nothing-matches"}); len(list) != 0 {
		t.Error("search matched an unrelated job")
	}

	byToken, err := st.SyncJobByWebhookToken(ctx, job.WebhookToken)
	if err != nil || byToken.ID != job.ID {
		t.Fatalf("webhook lookup failed: %v", err)
	}

	newToken, err := st.RegenerateWebhookToken(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newToken == job.WebhookToken {
		t.Error("token was not rotated")
	}

	if err := st.SetSyncJobEnabled(ctx, job.ID, false); err != nil {
		t.Fatal(err)
	}
	got, _ := st.SyncJobByID(ctx, job.ID)
	if got.Enabled {
		t.Error("job should be disabled")
	}

	if used, err := st.RemoteUsage(ctx, remote.ID); err != nil || used != 1 {
		t.Errorf("remote usage = %d (%v)", used, err)
	}
}

func TestChannelSelectionsOnJob(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	channel, err := st.CreateChannel(ctx, "Slack", "slack", `{"url":"https://hooks.example"}`, true)
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.CreateSyncJob(ctx, SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local", DestinationPath: "/b",
		Enabled: true, NotificationTrigger: "always", NotificationSelection: "selected",
		ChannelIDs: []int64{channel.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(job.Channels) != 1 || job.Channels[0].Name != "Slack" {
		t.Fatalf("channels not linked: %+v", job.Channels)
	}
	if job.Channels[0].Config.URL != "https://hooks.example" {
		t.Errorf("channel config not decoded: %+v", job.Channels[0].Config)
	}

	// Updating with no channel clears the selection.
	if err := st.UpdateSyncJob(ctx, job.ID, SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local", DestinationPath: "/b",
		Enabled: true, NotificationTrigger: "always", NotificationSelection: "all",
	}); err != nil {
		t.Fatal(err)
	}
	updated, _ := st.SyncJobByID(ctx, job.ID)
	if len(updated.Channels) != 0 {
		t.Errorf("expected no channels, got %d", len(updated.Channels))
	}
	if usage, _ := st.ChannelUsage(ctx, channel.ID); usage != 0 {
		t.Errorf("channel usage = %d, want 0", usage)
	}
}

func TestSchedules(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	job, err := st.CreateSyncJob(ctx, SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local", DestinationPath: "/b",
		Enabled: true, NotificationTrigger: "never", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	sch, err := st.CreateSchedule(ctx, job.ID, "Nightly", "0 3 * * *", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	active, err := st.ActiveSchedules(ctx)
	if err != nil || len(active) != 1 {
		t.Fatalf("active schedules = %d (%v)", len(active), err)
	}
	if active[0].JobName != "j" {
		t.Errorf("job name not joined: %q", active[0].JobName)
	}

	if err := st.UpdateSchedule(ctx, sch.ID, "Nightly", "0 4 * * *", false); err != nil {
		t.Fatal(err)
	}
	if active, _ = st.ActiveSchedules(ctx); len(active) != 0 {
		t.Error("disabled schedule still active")
	}

	// Disabling the job also hides its schedules from the scheduler.
	if err := st.UpdateSchedule(ctx, sch.ID, "Nightly", "0 4 * * *", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSyncJobEnabled(ctx, job.ID, false); err != nil {
		t.Fatal(err)
	}
	if active, _ = st.ActiveSchedules(ctx); len(active) != 0 {
		t.Error("schedule of a disabled job is still active")
	}

	// Deleting the job cascades to its schedules.
	if err := st.DeleteSyncJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ScheduleByID(ctx, sch.ID); err != ErrNotFound {
		t.Errorf("schedule survived the job: %v", err)
	}
}

func TestRunsAndCounters(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	job, err := st.CreateSyncJob(ctx, SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local", DestinationPath: "/b",
		Enabled: true, NotificationTrigger: "never", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}

	run, err := st.CreateRun(ctx, job.ID, 0, TriggerManual, RunQueued, false, 0, "Tester", "rsync --archive /a /b")
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := st.ActiveRunForJob(ctx, job.ID); err != nil || !busy {
		t.Fatalf("queued run not reported as active (%v)", err)
	}

	if err := st.MarkRunRunning(ctx, run.ID, "rsync --archive /a /b"); err != nil {
		t.Fatal(err)
	}
	exit := 0
	if err := st.FinishRun(ctx, run.ID, RunStats{
		Status: RunSuccess, ExitCode: exit, DurationMS: 1500,
		FilesTransferred: 12, BytesTransferred: 4096, Log: "done",
	}); err != nil {
		t.Fatal(err)
	}

	stored, err := st.RunByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != RunSuccess || stored.FilesTransferred != 12 || stored.Log != "done" {
		t.Fatalf("stored run = %+v", stored)
	}
	if stored.ExitCode == nil || *stored.ExitCode != 0 {
		t.Errorf("exit code = %v", stored.ExitCode)
	}
	if stored.Duration() != 1500*time.Millisecond {
		t.Errorf("duration = %v", stored.Duration())
	}
	if busy, _ := st.ActiveRunForJob(ctx, job.ID); busy {
		t.Error("finished run still counts as active")
	}

	counters, err := st.Counters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counters.Total != 1 || counters.Success != 1 || counters.BytesTotal != 4096 {
		t.Fatalf("counters = %+v", counters)
	}
	if counters.SuccessRate() != 100 {
		t.Errorf("success rate = %v", counters.SuccessRate())
	}

	runs, total, err := st.ListRuns(ctx, RunFilter{JobID: job.ID, Limit: 10})
	if err != nil || total != 1 || len(runs) != 1 {
		t.Fatalf("list runs: %d/%d (%v)", len(runs), total, err)
	}
	if runs[0].JobName != "j" {
		t.Errorf("job name not joined: %q", runs[0].JobName)
	}

	activity, err := st.ActivityByDay(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(activity) != 7 {
		t.Fatalf("activity days = %d, want 7", len(activity))
	}

	// A restart fails the runs it left behind.
	second := RunQueued
	again, err := st.CreateRun(ctx, job.ID, 0, TriggerSchedule, second, false, 0, "Scheduler", "rsync")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FailQueuedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ := st.RunByID(ctx, again.ID)
	if failed.Status != RunFailed || failed.ErrorMessage == "" {
		t.Fatalf("leftover run not failed: %+v", failed)
	}
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	user, err := st.CreateUser(ctx, "A", "a@example.com", "password123", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, user.ID, "hash", "csrf", "127.0.0.1", "agent", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	resolvedSession, resolvedUser, err := st.SessionByToken(ctx, "hash")
	if err != nil {
		t.Fatal(err)
	}
	if resolvedSession.ID != sess.ID || resolvedUser.ID != user.ID {
		t.Fatal("session resolved to the wrong row")
	}

	if err := st.DeleteSession(ctx, "hash"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SessionByToken(ctx, "hash"); err != ErrNotFound {
		t.Errorf("deleted session still resolves: %v", err)
	}

	// Expired sessions do not resolve.
	if _, err := st.CreateSession(ctx, user.ID, "short", "csrf2", "", "", -time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SessionByToken(ctx, "short"); err != ErrNotFound {
		t.Error("expired session resolved")
	}

	if _, err := st.CreateSession(ctx, user.ID, "keep", "c", "", "", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOtherSessions(ctx, user.ID, "keep"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SessionByToken(ctx, "keep"); err != nil {
		t.Errorf("kept session was deleted: %v", err)
	}
}

func TestAPITokens(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	user, err := st.CreateUser(ctx, "API", "api@example.com", "password123", RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	secret, token, err := st.GenerateAPIToken(ctx, user.ID, "CI", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) < 20 {
		t.Fatalf("token too short: %q", secret)
	}
	if token.TokenHash == secret {
		t.Error("token stored in clear")
	}

	owner, err := st.UserForAPIToken(ctx, secret)
	if err != nil || owner.ID != user.ID {
		t.Fatalf("token owner = %v (%v)", owner, err)
	}
	if _, err := st.UserForAPIToken(ctx, "fbt_wrong"); err != ErrNotFound {
		t.Error("a bogus token was accepted")
	}

	expired, _, err := st.GenerateAPIToken(ctx, user.ID, "old", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserForAPIToken(ctx, expired); err != ErrNotFound {
		t.Error("an expired token was accepted")
	}
}

func TestAuditLog(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	user, err := st.CreateUser(ctx, "A", "a@example.com", "password123", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"auth.login", "sync_job.create", "run.trigger"} {
		if err := st.Audit(ctx, &AuditEntry{
			UserID: user.ID, Actor: user.Email, Action: action,
			EntityType: "sync_job", EntityID: "1", Summary: "did " + action, IP: "10.0.0.1",
		}); err != nil {
			t.Fatal(err)
		}
	}

	entries, total, err := st.ListAudit(ctx, AuditFilter{Limit: 10})
	if err != nil || total != 3 || len(entries) != 3 {
		t.Fatalf("audit list: %d/%d (%v)", len(entries), total, err)
	}
	if entries[0].Action != "run.trigger" {
		t.Errorf("entries are not newest first: %q", entries[0].Action)
	}
	if entries[0].UserName != "A" {
		t.Errorf("user not joined: %q", entries[0].UserName)
	}

	filtered, total, err := st.ListAudit(ctx, AuditFilter{Action: "auth.login"})
	if err != nil || total != 1 {
		t.Fatalf("action filter: %d (%v)", total, err)
	}
	if filtered[0].Action != "auth.login" {
		t.Errorf("wrong row returned: %q", filtered[0].Action)
	}

	actions, err := st.AuditActions(ctx)
	if err != nil || len(actions) != 3 {
		t.Fatalf("actions = %v (%v)", actions, err)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	if got := st.Setting(ctx, "missing", "fallback"); got != "fallback" {
		t.Errorf("fallback = %q", got)
	}
	if err := st.SetSetting(ctx, "smtp_host", "mail.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "smtp_host", "mail2.example.com"); err != nil {
		t.Fatal(err)
	}
	all, err := st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if all["smtp_host"] != "mail2.example.com" {
		t.Errorf("upsert did not replace the value: %q", all["smtp_host"])
	}
}

func TestWebhooksAndRoles(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	hook, err := st.CreateWebhook(ctx, "Ops", "https://example.com/hook", "s3cret", []string{"run.failed", "run.success"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(hook.Events) != 2 {
		t.Fatalf("events = %v", hook.Events)
	}
	enabled, err := st.EnabledWebhooks(ctx)
	if err != nil || len(enabled) != 1 {
		t.Fatalf("enabled webhooks = %d (%v)", len(enabled), err)
	}
	if err := st.UpdateWebhook(ctx, hook.ID, "Ops", "https://example.com/hook", "", []string{"run.failed"}, false); err != nil {
		t.Fatal(err)
	}
	if enabled, _ = st.EnabledWebhooks(ctx); len(enabled) != 0 {
		t.Error("disabled webhook still returned")
	}

	if role, ok := ParseRole("OPERATOR"); !ok || role != RoleOperator {
		t.Errorf("ParseRole = %q, %v", role, ok)
	}
	if role, ok := ParseRole("root"); ok || role != "" {
		t.Errorf("unknown role accepted: %q", role)
	}
	for _, role := range Roles {
		if role.Label() == "" {
			t.Errorf("role %q has no label", role)
		}
	}
}
