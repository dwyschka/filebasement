package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/filebasement/filebasement/internal/config"
	"github.com/filebasement/filebasement/internal/crypt"
	"github.com/filebasement/filebasement/internal/engine"
	"github.com/filebasement/filebasement/internal/store"
)

type harness struct {
	server *Server
	http   *httptest.Server
	store  *store.Store
	engine *engine.Engine
	admin  *store.User
	viewer *store.User
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	cfg := &config.Config{
		AppName:           "Filebasement",
		Version:           "test",
		DataDir:           dir,
		LogDir:            dir,
		MaxConcurrentRuns: 1,
		RunLogLimit:       64 * 1024,
		RsyncBin:          "rsync",
		SshBin:            "ssh",
		SshpassBin:        "sshpass",
		MCPEnabled:        true,
	}
	box, err := crypt.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, cfg, box, logger)

	ctx := context.Background()
	admin, err := st.CreateUser(ctx, "Alice", "alice@example.com", "password123", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := st.CreateUser(ctx, "Vera", "vera@example.com", "password123", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}

	server := New(st, eng, cfg, logger, nil)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	return &harness{server: server, http: ts, store: st, engine: eng, admin: admin, viewer: viewer}
}

// token mints an API token for a user and returns the plaintext.
func (h *harness) token(t *testing.T, user *store.User) string {
	t.Helper()
	secret, _, err := h.store.GenerateAPIToken(context.Background(), user.ID, "test", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// rpc posts one JSON-RPC message and returns the decoded response.
func (h *harness) rpc(t *testing.T, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.http.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if len(bytes.TrimSpace(raw)) == 0 {
		return resp.StatusCode, nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("response is not JSON: %s", raw)
	}
	return resp.StatusCode, decoded
}

func (h *harness) call(t *testing.T, token, tool string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, resp := h.rpc(t, token, string(payload))
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result in %v", resp)
	}
	isError, _ := result["isError"].(bool)
	return result, isError
}

func TestRequiresAuthentication(t *testing.T) {
	h := newHarness(t)
	status, resp := h.rpc(t, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", status)
	}
	if resp["error"] == nil {
		t.Error("no error payload")
	}

	status, _ = h.rpc(t, "fbt_not-a-real-token", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("bogus token status = %d, want 401", status)
	}
}

func TestInitializeNegotiatesProtocol(t *testing.T) {
	h := newHarness(t)
	token := h.token(t, h.admin)

	status, resp := h.rpc(t, token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"claude","version":"1"}}}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	result := resp["result"].(map[string]any)
	if result["protocolVersion"] != "2025-03-26" {
		t.Errorf("negotiated %v, want the client's version", result["protocolVersion"])
	}
	if result["instructions"] == "" {
		t.Error("no instructions returned")
	}
	caps, _ := result["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Error("tools capability missing")
	}
	info := result["serverInfo"].(map[string]any)
	if info["name"] != "Filebasement" {
		t.Errorf("server name = %v", info["name"])
	}

	// An unknown version falls back to the newest supported one.
	_, resp = h.rpc(t, token, `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if got := resp["result"].(map[string]any)["protocolVersion"]; got != defaultVersion {
		t.Errorf("fallback version = %v, want %v", got, defaultVersion)
	}
}

func TestNotificationIsAcceptedWithoutAnswer(t *testing.T) {
	h := newHarness(t)
	token := h.token(t, h.admin)
	status, resp := h.rpc(t, token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if status != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", status)
	}
	if resp != nil {
		t.Errorf("notification answered with %v", resp)
	}
}

func TestToolsListExposesRsyncTools(t *testing.T) {
	h := newHarness(t)
	token := h.token(t, h.admin)
	status, resp := h.rpc(t, token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	result := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	names := map[string]bool{}
	for _, entry := range tools {
		tool := entry.(map[string]any)
		names[tool["name"].(string)] = true
		if tool["description"] == "" {
			t.Errorf("tool %v has no description", tool["name"])
		}
		if _, ok := tool["inputSchema"].(map[string]any); !ok {
			t.Errorf("tool %v has no input schema", tool["name"])
		}
	}
	for _, want := range []string{"get_overview", "list_sync_jobs", "get_sync_job", "trigger_sync", "list_runs", "get_run", "cancel_run", "list_remotes"} {
		if !names[want] {
			t.Errorf("tool %q is missing", want)
		}
	}
}

func TestListAndTriggerSync(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job, err := h.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name: "Local mirror", SourceType: "local", SourcePath: "/tmp/a",
		DestinationType: "local", DestinationPath: "/tmp/b", Enabled: true,
		Archive: true, NotificationTrigger: "failure", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateSchedule(ctx, job.ID, "Nightly", "0 3 * * *", true, 0); err != nil {
		t.Fatal(err)
	}
	token := h.token(t, h.admin)

	// Overview summarises the instance.
	result, isError := h.call(t, token, "get_overview", nil)
	if isError {
		t.Fatalf("get_overview failed: %v", result)
	}
	if text := resultText(result); !strings.Contains(text, "1 sync jobs") {
		t.Errorf("overview text = %q", text)
	}

	// Listing returns the job.
	result, _ = h.call(t, token, "list_sync_jobs", map[string]any{})
	structured := result["structuredContent"].(map[string]any)
	if structured["count"].(float64) != 1 {
		t.Errorf("count = %v", structured["count"])
	}

	// Details include the schedule.
	result, isError = h.call(t, token, "get_sync_job", map[string]any{"job_id": job.ID})
	if isError {
		t.Fatalf("get_sync_job failed: %v", result)
	}
	detail := result["structuredContent"].(map[string]any)
	schedules, _ := detail["schedules"].([]any)
	if len(schedules) != 1 {
		t.Fatalf("schedules = %v", detail["schedules"])
	}
	if cron := schedules[0].(map[string]any)["cron"]; cron != "0 3 * * *" {
		t.Errorf("cron = %v", cron)
	}

	// Triggering queues a run.
	result, isError = h.call(t, token, "trigger_sync", map[string]any{"job_id": job.ID, "dry_run": true})
	if isError {
		t.Fatalf("trigger_sync failed: %v", result)
	}
	payload := result["structuredContent"].(map[string]any)
	run := payload["run"].(map[string]any)
	runID := int64(run["id"].(float64))
	if run["status"] != store.RunQueued {
		t.Errorf("status = %v, want queued", run["status"])
	}
	if dryRun, _ := run["dry_run"].(bool); !dryRun {
		t.Error("dry run flag not set")
	}

	// The run can be read back.
	result, isError = h.call(t, token, "get_run", map[string]any{"run_id": runID})
	if isError {
		t.Fatalf("get_run failed: %v", result)
	}
	if got := result["structuredContent"].(map[string]any)["run"].(map[string]any)["id"]; int64(got.(float64)) != runID {
		t.Errorf("run id = %v", got)
	}

	// A second trigger for the same job is refused while one is active.
	result, isError = h.call(t, token, "trigger_sync", map[string]any{"job_id": job.ID})
	if !isError {
		t.Error("a second concurrent run was accepted")
	}
	if text := resultText(result); !strings.Contains(text, "already has a queued or running run") {
		t.Errorf("unexpected message: %q", text)
	}

	// Runs are listed with the job filter.
	result, _ = h.call(t, token, "list_runs", map[string]any{"job_id": job.ID, "limit": 5})
	runs := result["structuredContent"].(map[string]any)["runs"].([]any)
	if len(runs) != 1 {
		t.Errorf("runs = %d, want 1", len(runs))
	}

	// Remotes list is empty but valid.
	result, isError = h.call(t, token, "list_remotes", nil)
	if isError {
		t.Fatalf("list_remotes failed: %v", result)
	}
	if result["structuredContent"].(map[string]any)["count"].(float64) != 0 {
		t.Error("expected no remotes")
	}
}

func TestViewerCannotTrigger(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job, err := h.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local",
		DestinationPath: "/b", Enabled: true, NotificationTrigger: "never", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	token := h.token(t, h.viewer)

	result, isError := h.call(t, token, "trigger_sync", map[string]any{"job_id": job.ID})
	if !isError {
		t.Fatal("a viewer was allowed to trigger a run")
	}
	if text := resultText(result); !strings.Contains(text, "Permission denied") {
		t.Errorf("message = %q", text)
	}

	// Reads stay allowed for viewers.
	if _, isError := h.call(t, token, "list_sync_jobs", nil); isError {
		t.Error("a viewer cannot read the job list")
	}
}

func TestCancelRunTool(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job, err := h.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name: "j", SourceType: "local", SourcePath: "/a", DestinationType: "local",
		DestinationPath: "/b", Enabled: true, NotificationTrigger: "never", NotificationSelection: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.store.CreateRun(ctx, job.ID, 0, store.TriggerWebhook, store.RunQueued, false, 0, "test", "rsync")
	if err != nil {
		t.Fatal(err)
	}
	token := h.token(t, h.admin)

	result, isError := h.call(t, token, "cancel_run", map[string]any{"run_id": run.ID})
	if isError {
		t.Fatalf("cancel_run failed: %v", result)
	}
	stored, err := h.store.RunByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != store.RunCancelled {
		t.Errorf("status = %v, want cancelled", stored.Status)
	}

	// Cancelling twice reports the final state instead of silently succeeding.
	result, isError = h.call(t, token, "cancel_run", map[string]any{"run_id": run.ID})
	if !isError {
		t.Error("cancelling a finished run succeeded")
	}
	if text := resultText(result); !strings.Contains(text, "already cancelled") {
		t.Errorf("message = %q", text)
	}
}

func TestUnknownToolAndMethod(t *testing.T) {
	h := newHarness(t)
	token := h.token(t, h.admin)

	status, resp := h.rpc(t, token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	errPayload, _ := resp["error"].(map[string]any)
	if errPayload == nil || !strings.Contains(errPayload["message"].(string), "unknown tool") {
		t.Errorf("unexpected response: %v", resp)
	}

	_, resp = h.rpc(t, token, `{"jsonrpc":"2.0","id":4,"method":"does/not/exist"}`)
	errPayload, _ = resp["error"].(map[string]any)
	if errPayload == nil || errPayload["code"].(float64) != -32601 {
		t.Errorf("expected method-not-found, got %v", resp)
	}

	// Malformed JSON is a parse error.
	status, resp = h.rpc(t, token, `{"jsonrpc":`)
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if resp["error"].(map[string]any)["code"].(float64) != -32700 {
		t.Errorf("expected parse error, got %v", resp)
	}
}

func TestBatchesAndTransport(t *testing.T) {
	h := newHarness(t)
	token := h.token(t, h.admin)

	body := `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`
	req, _ := http.NewRequest(http.MethodPost, h.http.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var batch []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&batch); err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 {
		t.Fatalf("batch answered %d messages, want 2 (notifications are silent)", len(batch))
	}

	// GET is not used by this stateless server.
	getResp, err := http.Get(h.http.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", getResp.StatusCode)
	}
	if allow := getResp.Header.Get("Allow"); !strings.Contains(allow, "POST") {
		t.Errorf("Allow header = %q", allow)
	}

	// DELETE ends a session and is a no-op here.
	delReq, _ := http.NewRequest(http.MethodDelete, h.http.URL+"/mcp", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	defer delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE status = %d, want 204", delResp.StatusCode)
	}
}

func TestDisabledEndpoint(t *testing.T) {
	h := newHarness(t)
	h.server.Cfg.MCPEnabled = false
	status, _ := h.rpc(t, h.token(t, h.admin), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when disabled", status)
	}
}

func TestSessionFallbackAuth(t *testing.T) {
	h := newHarness(t)
	// Rebuild the server with an authenticator that mimics a logged-in browser.
	server := New(h.store, h.engine, h.server.Cfg, h.server.Log, func(*http.Request) (*store.User, bool) {
		return h.admin, true
	})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 via the session fallback", resp.StatusCode)
	}
}

// resultText pulls the text content out of a tool result.
func resultText(result map[string]any) string {
	content, _ := result["content"].([]any)
	var b strings.Builder
	for _, entry := range content {
		block, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if text, ok := block["text"].(string); ok {
			b.WriteString(text)
		}
	}
	return b.String()
}
