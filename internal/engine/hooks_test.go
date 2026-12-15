package engine

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dwyschka/filebasement/internal/config"
	"github.com/dwyschka/filebasement/internal/store"
)

func TestShouldRunPostScript(t *testing.T) {
	cases := []struct {
		when   string
		status string
		want   bool
	}{
		{"success", store.RunSuccess, true},
		{"success", store.RunFailed, false},
		{"always", store.RunSuccess, true},
		{"always", store.RunFailed, true},
		{"failure", store.RunSuccess, false},
		{"failure", store.RunFailed, true},
		{"", store.RunSuccess, true},      // empty falls back to success
		{"bogus", store.RunFailed, false}, // unknown values are treated as success
	}
	for _, tc := range cases {
		if got := shouldRunPostScript(tc.when, tc.status); got != tc.want {
			t.Errorf("shouldRunPostScript(%q, %q) = %v, want %v", tc.when, tc.status, got, tc.want)
		}
	}
	if got := NormalisePostScriptWhen(" ALWAYS "); got != PostScriptAlways {
		t.Errorf("NormalisePostScriptWhen = %q, want %q", got, PostScriptAlways)
	}
}

func hookEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		AppName:           "Filebasement",
		AppURL:            "https://sync.example.com",
		DataDir:           dir,
		LogDir:            dir,
		BashBin:           "sh",
		PostScriptTimeout: 5 * time.Second,
		MaxConcurrentRuns: 1,
		RunLogLimit:       64 * 1024,
	}
	return New(nil, cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestRunPostScriptSkipsWithoutScript(t *testing.T) {
	e := hookEngine(t)
	res := e.RunPostScript(context.Background(), &store.SyncJob{PostScriptWhen: PostScriptAlways},
		&store.Run{ID: 1}, store.RunSuccess, store.RunStats{})
	if res.Ran {
		t.Fatal("a job without a script ran one")
	}
	if postScriptLog(res) != "" {
		t.Fatalf("expected no log section, got %q", postScriptLog(res))
	}
}

func TestRunPostScriptSkipsWhenOutcomeDoesNotMatch(t *testing.T) {
	e := hookEngine(t)
	job := &store.SyncJob{PostScript: "touch should-not-exist", PostScriptWhen: PostScriptOnSuccess}
	res := e.RunPostScript(context.Background(), job, &store.Run{ID: 2}, store.RunFailed, store.RunStats{})
	if res.Ran {
		t.Fatal("the script ran although the job only asks for successful runs")
	}
	if _, err := os.Stat(filepath.Join(e.Cfg.DataDir, "should-not-exist")); err == nil {
		t.Fatal("the script created its file although it should not have run")
	}
}

func TestRunPostScriptPassesEnvironment(t *testing.T) {
	e := hookEngine(t)
	job := &store.SyncJob{
		ID: 7, Name: "Web assets", SourceType: "remote", SourceRemoteName: "vps",
		SourcePath: "/srv/www", DestinationType: "local", DestinationPath: "/srv/backup",
		PostScript:     `echo "job=$FB_JOB_NAME run=$FB_RUN_ID status=$FB_RUN_STATUS dry=$FB_DRY_RUN files=$FB_FILES"; echo "dest=$FB_DESTINATION"; pwd`,
		PostScriptWhen: PostScriptOnSuccess,
	}
	run := &store.Run{ID: 42, Trigger: "manual"}
	res := e.RunPostScript(context.Background(), job, run, store.RunSuccess, store.RunStats{FilesTransferred: 3})

	if !res.Ran || res.Err != nil {
		t.Fatalf("ran=%v err=%v, want a successful run", res.Ran, res.Err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", res.ExitCode)
	}
	for _, want := range []string{
		"job=Web assets", "run=42", "status=success", "dry=false", "files=3",
		"dest=/srv/backup", e.Cfg.DataDir,
	} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("output misses %q:\n%s", want, res.Output)
		}
	}

	section := postScriptLog(res)
	if !strings.HasPrefix(section, "--- post-sync script") || !strings.Contains(section, "exit 0") {
		t.Errorf("unexpected log section:\n%s", section)
	}
}

func TestRunPostScriptReportsFailure(t *testing.T) {
	e := hookEngine(t)
	job := &store.SyncJob{PostScript: "echo before the error; exit 3", PostScriptWhen: PostScriptAlways}
	res := e.RunPostScript(context.Background(), job, &store.Run{ID: 3}, store.RunSuccess, store.RunStats{})

	if !res.Ran || res.Err == nil {
		t.Fatal("a non-zero exit was not reported")
	}
	if res.ExitCode != 3 {
		t.Errorf("exit = %d, want 3", res.ExitCode)
	}
	if !strings.Contains(res.Err.Error(), "code 3") {
		t.Errorf("error = %q, want the exit code in it", res.Err)
	}
	if !strings.Contains(res.Output, "before the error") {
		t.Errorf("output was not captured:\n%s", res.Output)
	}
	if !strings.Contains(postScriptLog(res), "exit 3") {
		t.Errorf("log section misses the exit code:\n%s", postScriptLog(res))
	}
}

func TestRunPostScriptTimesOut(t *testing.T) {
	e := hookEngine(t)
	e.Cfg.PostScriptTimeout = 150 * time.Millisecond
	job := &store.SyncJob{PostScript: "sleep 10", PostScriptWhen: PostScriptAlways}

	started := time.Now()
	res := e.RunPostScript(context.Background(), job, &store.Run{ID: 4}, store.RunSuccess, store.RunStats{})
	elapsed := time.Since(started)

	if !res.Ran || !res.TimedOut {
		t.Fatalf("ran=%v timedOut=%v, want a timeout", res.Ran, res.TimedOut)
	}
	if elapsed > 3*time.Second {
		t.Errorf("the hook ran %s, the timeout was not enforced", elapsed)
	}
	if !strings.Contains(postScriptLog(res), "timed out") {
		t.Errorf("log section does not mention the timeout:\n%s", postScriptLog(res))
	}
}
