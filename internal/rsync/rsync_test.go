package rsync

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTargetArgsBuildsSwitches(t *testing.T) {
	opts := Options{
		Archive:     true,
		Compress:    true,
		Checksum:    true,
		DeleteExtra: true,
		DryRun:      true,
		BandwidthKB: 500,
		Excludes:    []string{"*.log", "", "cache/"},
		ExtraArgs:   []string{"--partial", "  "},
	}
	args := TargetArgs("/src/", "backup@host:/dst/", opts, []string{"ssh", "-p", "2222", "-i", "/k"})

	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--archive", "--compress", "--checksum", "--delete", "--dry-run",
		"--bwlimit 500", "--exclude *.log", "--exclude cache/", "--partial",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "--exclude  ") {
		t.Error("empty exclude pattern was passed through")
	}
	if !strings.Contains(joined, "-e ssh -p 2222 -i /k") {
		t.Errorf("ssh prefix missing: %q", joined)
	}
	if got := args[len(args)-2]; got != "/src/" {
		t.Errorf("source = %q, want /src/", got)
	}
	if got := args[len(args)-1]; got != "backup@host:/dst/" {
		t.Errorf("destination = %q, want backup@host:/dst/", got)
	}
}

func TestTargetArgsOmitsSSHWhenLocal(t *testing.T) {
	args := TargetArgs("/a", "/b", Options{Archive: true}, nil)
	for _, a := range args {
		if a == "-e" {
			t.Fatalf("local transfer must not pass -e: %v", args)
		}
	}
}

func TestRenderQuotesUnsafeArguments(t *testing.T) {
	got := Render([]string{"--exclude", "my dir/*.log", "--bwlimit", "100"})
	if !strings.Contains(got, "'my dir/*.log'") {
		t.Errorf("quoting missing: %s", got)
	}
	if strings.HasPrefix(got, "rsync ") == false {
		t.Errorf("command should start with rsync: %s", got)
	}
}

func TestParseStatsModernRsync(t *testing.T) {
	output := `>f+++++++++ index.html
Number of files: 1,234 (reg: 1,000, dir: 234)
Number of created files: 12
Number of regular files transferred: 1,024
Total file size: 1,234,567 bytes
Total transferred file size: 987,654 bytes
sent 12,345 bytes  received 5,678 bytes  1,234.00 bytes/sec
`
	st := ParseStats(output)
	if st.FilesTransferred != 1024 {
		t.Errorf("files = %d, want 1024", st.FilesTransferred)
	}
	if st.BytesTransferred != 987654 {
		t.Errorf("bytes = %d, want 987654", st.BytesTransferred)
	}
}

func TestParseStatsLegacyRsync(t *testing.T) {
	output := `Number of files transferred: 2
Total transferred file size: 12 B
sent 275 bytes  received 76 bytes  702.00 bytes/sec
`
	st := ParseStats(output)
	if st.FilesTransferred != 2 {
		t.Errorf("files = %d, want 2", st.FilesTransferred)
	}
	if st.BytesTransferred != 12 {
		t.Errorf("bytes = %d, want 12", st.BytesTransferred)
	}
}

func TestParseStatsFallsBackToSentBytes(t *testing.T) {
	st := ParseStats("sent 4,096 bytes  received 32 bytes  1.00 bytes/sec\n")
	if st.BytesTransferred != 4096 {
		t.Errorf("bytes = %d, want 4096", st.BytesTransferred)
	}
	if st.FilesTransferred != 0 {
		t.Errorf("files = %d, want 0", st.FilesTransferred)
	}
}

func TestParseNumberUnits(t *testing.T) {
	cases := map[string]int64{
		"12":      12,
		"12,345":  12345,
		"1.5K":    1536,
		"512 B":   512,
		"2.0 M":   2 * 1024 * 1024,
		"garbage": 0,
		"":        0,
	}
	for input, want := range cases {
		if got := parseNumber(input); got != want {
			t.Errorf("parseNumber(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestLogBufferTruncates(t *testing.T) {
	buf := NewLogBuffer(8)
	if _, err := buf.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "01234567") {
		t.Errorf("unexpected content: %q", out)
	}
	if !strings.Contains(out, "truncated") {
		t.Errorf("truncation marker missing: %q", out)
	}
}

func TestRunReportsMissingBinary(t *testing.T) {
	buf := NewLogBuffer(1024)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := Run(ctx, "/nonexistent/rsync-binary", Command{Args: []string{"--version"}}, buf)
	if err == nil {
		t.Fatal("expected an error for a missing binary")
	}
}
