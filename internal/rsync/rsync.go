// Package rsync builds and runs the rsync command line for a sync job.
package rsync

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options are the transfer switches exposed on a sync job.
type Options struct {
	Archive     bool
	DeleteExtra bool
	Compress    bool
	Checksum    bool
	DryRun      bool
	BandwidthKB int
	Excludes    []string
	ExtraArgs   []string
}

// Command is a built rsync invocation.
type Command struct {
	Args []string
	Env  []string
	// Display is the shell-safe rendering shown in the UI.
	Display string
}

// TargetArgs assembles the rsync argument list. The caller renders the two
// targets ("/local/path" or "user@host:/path"); the ssh command prefix is
// passed as sshShell when either side is remote.
func TargetArgs(source, destination string, opts Options, sshShell []string) []string {
	args := []string{"--stats", "--out-format=%i %n%L"}
	if opts.Archive {
		args = append(args, "--archive")
	}
	if opts.Compress {
		args = append(args, "--compress")
	}
	if opts.Checksum {
		args = append(args, "--checksum")
	}
	if opts.DeleteExtra {
		args = append(args, "--delete")
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}
	if opts.BandwidthKB > 0 {
		args = append(args, "--bwlimit", strconv.Itoa(opts.BandwidthKB))
	}
	for _, pattern := range opts.Excludes {
		if pattern = strings.TrimSpace(pattern); pattern != "" {
			args = append(args, "--exclude", pattern)
		}
	}
	for _, extra := range opts.ExtraArgs {
		if extra = strings.TrimSpace(extra); extra != "" {
			args = append(args, extra)
		}
	}
	if len(sshShell) > 0 {
		args = append(args, "-e", strings.Join(sshShell, " "))
	}
	args = append(args, source, destination)
	return args
}

const maxArgDisplay = 180

// Render quotes arguments so the shown command can be pasted in a shell.
func Render(args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, "rsync")
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'$&|;<>()*?[]{}!`\\") {
			parts = append(parts, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
			continue
		}
		parts = append(parts, a)
	}
	out := strings.Join(parts, " ")
	if len(out) > maxArgDisplay*4 {
		out = out[:maxArgDisplay*4] + " …"
	}
	return out
}

// Stats is what rsync reports on the "--stats" lines.
type Stats struct {
	FilesTransferred int64
	BytesTransferred int64
}

var (
	filesRe = regexp.MustCompile(`(?m)^Number of (?:regular )?files transferred: ([\d,.]+)`)
	sizeRe  = regexp.MustCompile(`(?m)^Total transferred file size: ([\d,.]+)`)
	sentRe  = regexp.MustCompile(`(?m)^sent ([\d,.]+) bytes`)
)

// ParseStats reads the counters out of an rsync output buffer.
func ParseStats(output string) Stats {
	var st Stats
	if m := filesRe.FindStringSubmatch(output); m != nil {
		st.FilesTransferred = parseNumber(m[1])
	}
	if m := sizeRe.FindStringSubmatch(output); m != nil {
		st.BytesTransferred = parseNumber(m[1])
	}
	if st.BytesTransferred == 0 {
		if m := sentRe.FindStringSubmatch(output); m != nil {
			st.BytesTransferred = parseNumber(m[1])
		}
	}
	return st
}

// parseNumber reads a count rsync prints either as plain bytes ("12345"),
// grouped ("12,345") or with a unit ("1.23M", "512.00K").
func parseNumber(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	multiplier := int64(1)
	if last := s[len(s)-1]; last == 'K' || last == 'M' || last == 'G' || last == 'T' {
		switch last {
		case 'K':
			multiplier = 1024
		case 'M':
			multiplier = 1024 * 1024
		case 'G':
			multiplier = 1024 * 1024 * 1024
		case 'T':
			multiplier = 1024 * 1024 * 1024 * 1024
		}
		s = strings.TrimSpace(s[:len(s)-1])
	}
	s = strings.TrimSuffix(s, "B")
	s = strings.ReplaceAll(s, ",", "")

	if !strings.Contains(s, ".") {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return 0
		}
		return n * multiplier
	}

	value, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		// A dot may also be a thousands separator in some locales.
		if n, err := strconv.ParseInt(strings.ReplaceAll(s, ".", ""), 10, 64); err == nil {
			return n
		}
		return 0
	}
	return int64(value * float64(multiplier))
}

// LogBuffer is a limited, line-buffered sink for the child's output.
type LogBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
	// OnFlush is called periodically with the current text.
	OnFlush func(string)
}

// NewLogBuffer caps the stored output at limit bytes.
func NewLogBuffer(limit int) *LogBuffer {
	return &LogBuffer{limit: limit}
}

// Write implements io.Writer.
func (l *LogBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	remaining := l.limit - l.buf.Len()
	if remaining <= 0 {
		l.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		l.buf.Write(p[:remaining])
		l.truncated = true
		return len(p), nil
	}
	return l.buf.Write(p)
}

// String returns the captured output, with a marker when it was cut.
func (l *LogBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.buf.String()
	if l.truncated {
		s += "\n… output truncated …\n"
	}
	return s
}

// Run executes rsync and streams its combined output into the buffer.
func Run(ctx context.Context, bin string, cmd Command, out *LogBuffer) (int, time.Duration, error) {
	c := exec.CommandContext(ctx, bin, cmd.Args...)
	c.Env = append(os.Environ(), cmd.Env...)
	c.Stdout = out
	c.Stderr = out

	started := time.Now()
	err := c.Run()
	elapsed := time.Since(started)

	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
			if ctx.Err() != nil {
				return exitCode, elapsed, fmt.Errorf("cancelled")
			}
			return exitCode, elapsed, fmt.Errorf("rsync exited with code %d", exitCode)
		}
		return -1, elapsed, err
	}
	return exitCode, elapsed, nil
}
