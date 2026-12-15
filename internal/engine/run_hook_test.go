package engine

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dwyschka/filebasement/internal/config"
	"github.com/dwyschka/filebasement/internal/crypt"
	"github.com/dwyschka/filebasement/internal/store"
)

// runHarness is a real store and engine with a fake rsync binary.
type runHarness struct {
	store  *store.Store
	engine *Engine
	cfg    *config.Config
	dir    string
}

func newRunHarness(t *testing.T, rsyncExit int) *runHarness {
	t.Helper()
	dir := t.TempDir()

	fake := filepath.Join(dir, "fake-rsync")
	script := "#!/bin/sh\necho 'Number of files: 2'\nexit " + strconv.Itoa(rsyncExit) + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	cfg := &config.Config{
		AppName:           "Filebasement",
		AppURL:            "https://sync.example.com",
		DataDir:           dir,
		LogDir:            dir,
		RsyncBin:          fake,
		SshBin:            "ssh",
		SshpassBin:        "sshpass",
		BashBin:           "sh",
		PostScriptTimeout: 5 * time.Second,
		MaxConcurrentRuns: 1,
		RunLogLimit:       64 * 1024,
		SchedulerEnabled:  false,
	}
	box, err := crypt.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	eng := New(st, cfg, box, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	eng.Start(ctx)
	t.Cleanup(cancel)

	return &runHarness{store: st, engine: eng, cfg: cfg, dir: dir}
}

// createJob stores a local job whose destination is a temp directory.
func (h *runHarness) createJob(t *testing.T, name, postScript, when string) *store.SyncJob {
	t.Helper()
	ctx := context.Background()
	user, err := h.store.CreateUser(ctx, "Alice", "alice@example.com", "password123", store.RoleAdmin)
	if err != nil && !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatal(err)
	}
	if user == nil {
		if user, err = h.store.UserByEmail(ctx, "alice@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(h.dir, "source")
	dst := filepath.Join(h.dir, "destination")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	job, err := h.store.CreateSyncJob(ctx, store.SyncJobInput{
		Name:            name,
		SourceType:      "local",
		SourcePath:      src,
		DestinationType: "local",
		DestinationPath: dst,
		Enabled:         true,
		Archive:         true,
		PostScript:      postScript,
		PostScriptWhen:  when,
		CreatedBy:       user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// finishRun waits until the run reached a final state.
func (h *runHarness) finishRun(t *testing.T, id int64) *store.Run {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		run, err := h.store.RunByID(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		switch run.Status {
		case store.RunSuccess, store.RunFailed, store.RunCancelled:
			return run
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("run %d did not finish in time", id)
	return nil
}

func (h *runHarness) run(t *testing.T, job *store.SyncJob) *store.Run {
	t.Helper()
	run, err := h.engine.Trigger(context.Background(), job, "manual", 0, "test", false)
	if err != nil {
		t.Fatalf("trigger: %v", err)
	}
	return h.finishRun(t, run.ID)
}

func TestRunExecutesPostScriptAfterSuccess(t *testing.T) {
	h := newRunHarness(t, 0)
	marker := filepath.Join(h.dir, "hook-ran")
	job := h.createJob(t, "Daily mirror",
		"echo \"hook for $FB_JOB_NAME\"; touch "+marker, PostScriptOnSuccess)

	run := h.run(t, job)

	if run.Status != store.RunSuccess {
		t.Fatalf("status = %q (%s), want success", run.Status, run.ErrorMessage)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the post-sync script did not run: %v", err)
	}
	if !strings.Contains(run.Log, "--- post-sync script") {
		t.Errorf("the run log has no hook section:\n%s", run.Log)
	}
	if !strings.Contains(run.Log, "hook for Daily mirror") {
		t.Errorf("the hook output is missing from the run log:\n%s", run.Log)
	}
	if strings.Contains(run.Log, "post-sync script running") {
		t.Error("the placeholder header was left in the log")
	}
	if !strings.Contains(run.Log, "exit 0") {
		t.Errorf("the log does not report the exit code:\n%s", run.Log)
	}
}

func TestRunSkipsPostScriptWhenOutcomeDoesNotMatch(t *testing.T) {
	h := newRunHarness(t, 0)
	marker := filepath.Join(h.dir, "must-not-exist")
	job := h.createJob(t, "Success only", "touch "+marker, PostScriptOnFailure)

	run := h.run(t, job)

	if run.Status != store.RunSuccess {
		t.Fatalf("status = %q, want success", run.Status)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the script ran although it only asks for failures")
	}
	if strings.Contains(run.Log, "post-sync script") {
		t.Errorf("the log mentions a hook that never ran:\n%s", run.Log)
	}
}

func TestFailedPostScriptMarksTheRunFailed(t *testing.T) {
	h := newRunHarness(t, 0)
	job := h.createJob(t, "Broken hook", "echo about to fail; exit 7", PostScriptAlways)

	run := h.run(t, job)

	if run.Status != store.RunFailed {
		t.Fatalf("status = %q, want failed", run.Status)
	}
	if !strings.Contains(run.ErrorMessage, "code 7") {
		t.Errorf("error message = %q, want the exit code", run.ErrorMessage)
	}
	if !strings.Contains(run.Log, "about to fail") || !strings.Contains(run.Log, "exit 7") {
		t.Errorf("unexpected log:\n%s", run.Log)
	}
}

func TestPostScriptRunsForFailedTransfers(t *testing.T) {
	h := newRunHarness(t, 23)
	marker := filepath.Join(h.dir, "failure-hook")
	job := h.createJob(t, "Failing transfer", "echo \"saw $FB_RUN_STATUS\"; touch "+marker, PostScriptAlways)

	run := h.run(t, job)

	if run.Status != store.RunFailed {
		t.Fatalf("status = %q, want failed", run.Status)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the hook did not run for a failed transfer: %v", err)
	}
	if !strings.Contains(run.Log, "saw failed") {
		t.Errorf("the hook did not see FB_RUN_STATUS=failed:\n%s", run.Log)
	}
}
