package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/dwyschka/filebasement/internal/store"
)

// The values of SyncJob.PostScriptWhen: when the hook fires.
const (
	// PostScriptOnSuccess runs after a successful transfer (the default).
	PostScriptOnSuccess = "success"
	// PostScriptAlways runs after every finished transfer.
	PostScriptAlways = "always"
	// PostScriptOnFailure runs only when the transfer failed.
	PostScriptOnFailure = "failure"
)

// NormalisePostScriptWhen maps free input onto the three supported values.
func NormalisePostScriptWhen(when string) string {
	switch strings.ToLower(strings.TrimSpace(when)) {
	case PostScriptAlways:
		return PostScriptAlways
	case PostScriptOnFailure:
		return PostScriptOnFailure
	default:
		return PostScriptOnSuccess
	}
}

// shouldRunPostScript reports whether the hook applies to this outcome.
func shouldRunPostScript(when, status string) bool {
	switch NormalisePostScriptWhen(when) {
	case PostScriptAlways:
		return true
	case PostScriptOnFailure:
		return status == store.RunFailed
	default:
		return status == store.RunSuccess
	}
}

// HookResult describes what the post-sync script did.
type HookResult struct {
	// Ran is false when there was no script or the outcome did not match.
	Ran      bool
	Output   string
	ExitCode int
	TimedOut bool
	Duration time.Duration
	Err      error
}

// RunPostScript executes the job's hook when the outcome matches its trigger
// and returns the captured output. The caller appends that output to the run
// log and turns a non-zero exit into a failed run.
func (e *Engine) RunPostScript(ctx context.Context, job *store.SyncJob, run *store.Run, status string, stats store.RunStats) HookResult {
	var res HookResult
	script := strings.TrimSpace(job.PostScript)
	if script == "" || !shouldRunPostScript(job.PostScriptWhen, status) {
		return res
	}

	timeout := e.Cfg.PostScriptTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	scriptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(scriptCtx, e.Cfg.BashBin, "-c", script)
	cmd.Dir = e.Cfg.DataDir
	cmd.Env = append(os.Environ(), e.postScriptEnv(job, run, status, stats)...)
	// Own process group, so a timeout also kills what the script started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	started := time.Now()
	err := cmd.Run()
	res.Ran = true
	res.Duration = time.Since(started)
	res.Output = buf.String()
	res.TimedOut = scriptCtx.Err() == context.DeadlineExceeded
	res.ExitCode = cmd.ProcessState.ExitCode()

	switch {
	case res.TimedOut:
		res.Err = fmt.Errorf("the post-sync script did not finish within %s", timeout)
	case err != nil && res.ExitCode > 0:
		res.Err = fmt.Errorf("the post-sync script exited with code %d", res.ExitCode)
	case err != nil && ctx.Err() != nil:
		res.Err = errors.New("the post-sync script was cancelled")
	case err != nil:
		res.Err = fmt.Errorf("the post-sync script could not be started: %w", err)
	}
	return res
}

// postScriptLog renders the hook output as one section of the run log.
func postScriptLog(res HookResult) string {
	if !res.Ran {
		return ""
	}
	var b strings.Builder
	b.WriteString("--- post-sync script " + strings.Repeat("-", 40) + "\n")
	out := strings.TrimRight(res.Output, "\n")
	if out != "" {
		b.WriteString(out + "\n")
	}
	verdict := fmt.Sprintf("exit %d", res.ExitCode)
	switch {
	case res.TimedOut:
		verdict = "timed out"
	case res.ExitCode < 0:
		verdict = "failed"
	}
	fmt.Fprintf(&b, "--- post-sync script %s after %.1fs ---\n", verdict, res.Duration.Seconds())
	return b.String()
}

// postScriptEnv is the contract a hook can rely on: everything it needs to
// find the files it just moved, without parsing the log.
func (e *Engine) postScriptEnv(job *store.SyncJob, run *store.Run, status string, stats store.RunStats) []string {
	dryRun := "false"
	if run.DryRun || job.DryRun {
		dryRun = "true"
	}
	env := []string{
		"FB_JOB_ID=" + fmt.Sprint(job.ID),
		"FB_JOB_NAME=" + job.Name,
		"FB_RUN_ID=" + fmt.Sprint(run.ID),
		"FB_RUN_STATUS=" + status,
		"FB_RUN_TRIGGER=" + run.Trigger,
		"FB_DRY_RUN=" + dryRun,
		"FB_EXIT_CODE=" + fmt.Sprint(stats.ExitCode),
		"FB_FILES=" + fmt.Sprint(stats.FilesTransferred),
		"FB_BYTES=" + fmt.Sprint(stats.BytesTransferred),
		"FB_DURATION_MS=" + fmt.Sprint(stats.DurationMS),
		"FB_SOURCE=" + job.SourceLabel(),
		"FB_DESTINATION=" + job.DestinationLabel(),
		"FB_SOURCE_PATH=" + job.SourcePath,
		"FB_DESTINATION_PATH=" + job.DestinationPath,
		"FB_DATA_DIR=" + e.Cfg.DataDir,
		"FB_APP_NAME=" + e.Cfg.AppName,
	}
	if e.Cfg.AppURL != "" {
		env = append(env,
			"FB_APP_URL="+e.Cfg.AppURL,
			fmt.Sprintf("FB_RUN_URL=%s/runs/%d", e.Cfg.AppURL, run.ID),
		)
	}
	return env
}
