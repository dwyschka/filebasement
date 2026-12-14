package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/filebasement/filebasement/internal/store"
)

func TestValidateCron(t *testing.T) {
	valid := []string{
		"* * * * *",
		"0 3 * * *",
		"*/15 * * * *",
		"0 4 * * 0",
		"30 2 1 * *",
	}
	for _, expr := range valid {
		if err := ValidateCron(expr); err != nil {
			t.Errorf("ValidateCron(%q) = %v, want nil", expr, err)
		}
	}

	invalid := []string{"", "0 3 * *", "not a cron", "60 3 * * *"}
	for _, expr := range invalid {
		if err := ValidateCron(expr); err == nil {
			t.Errorf("ValidateCron(%q) accepted an invalid expression", expr)
		}
	}
}

func TestNextRun(t *testing.T) {
	from := time.Date(2026, 3, 1, 10, 30, 15, 0, time.UTC)

	next, err := NextRun("*/15 * * * *", from)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 1, 10, 45, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Errorf("next = %v, want %v", next, want)
	}

	next, err = NextRun("0 3 * * *", from)
	if err != nil {
		t.Fatal(err)
	}
	if !next.Equal(time.Date(2026, 3, 2, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("daily next = %v", next)
	}

	if _, err := NextRun("bogus", from); err == nil {
		t.Error("invalid expression returned a time")
	}
}

func TestDescribeCron(t *testing.T) {
	cases := map[string]string{
		"0 * * * *":    "Every hour",
		"* * * * *":    "Every minute",
		"*/10 * * * *": "Every 10 minutes",
		"0 3 * * *":    "Daily at 03:00",
		"30 4 * * 0":   "Sundays at 04:30",
		"bad":          "",
	}
	for expr, want := range cases {
		if got := DescribeCron(expr); got != want {
			t.Errorf("DescribeCron(%q) = %q, want %q", expr, got, want)
		}
	}
}

func TestNormalizeKey(t *testing.T) {
	key := "-----BEGIN KEY-----\r\nabc\r\n-----END KEY-----"
	got := normalizeKey(key)
	if strings.Contains(got, "\r") {
		t.Error("carriage returns were not stripped")
	}
	if !strings.HasSuffix(got, "\n") {
		t.Error("key must end with a newline for ssh")
	}
	if strings.HasSuffix(got, "\n\n") {
		t.Error("key must end with exactly one newline")
	}
	if normalizeKey("   ") != "" {
		t.Error("blank key should stay blank")
	}
}

func TestSplitHelpers(t *testing.T) {
	lines := splitLines("*.log\n\n cache/ \n")
	if len(lines) != 2 || lines[0] != "*.log" || lines[1] != "cache/" {
		t.Errorf("splitLines = %#v", lines)
	}
	if fields := splitFields("  --partial   --chown=a:b "); len(fields) != 2 {
		t.Errorf("splitFields = %#v", fields)
	}
}

func TestLastLines(t *testing.T) {
	output := "line 1\nline 2\n\nline 3\n"
	got := lastLines(output, 3)
	if got != "line 2 | line 3" {
		t.Errorf("lastLines = %q", got)
	}
	if lastLines("", 3) != "" {
		t.Error("empty output should stay empty")
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:           "0 B",
		512:         "512 B",
		1024:        "1.0 KiB",
		1536:        "1.5 KiB",
		1024 * 1024: "1.0 MiB",
	}
	for input, want := range cases {
		if got := humanBytes(input); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", input, got, want)
		}
	}
}

func TestHookWants(t *testing.T) {
	hook := &store.Webhook{Events: []string{"run.failed", "run.success"}}
	if !hookWants(hook, "run.failed") {
		t.Error("subscribed event was skipped")
	}
	if hookWants(hook, "run.started") {
		t.Error("unsubscribed event was delivered")
	}
	// A cancelled run reaches subscribers of run.failed.
	if !hookWants(hook, "run.cancelled") {
		t.Error("cancelled runs should reach run.failed subscribers")
	}
}

func TestShouldNotifyChannels(t *testing.T) {
	failed := &store.Run{Status: store.RunFailed}
	success := &store.Run{Status: store.RunSuccess}

	failureOnly := &store.SyncJob{NotificationTrigger: "failure"}
	always := &store.SyncJob{NotificationTrigger: "always"}
	never := &store.SyncJob{NotificationTrigger: "never"}

	if !shouldNotifyChannels(failureOnly, failed) {
		t.Error("failure should notify on failure")
	}
	if shouldNotifyChannels(failureOnly, success) {
		t.Error("failure policy notified a success")
	}
	if !shouldNotifyChannels(always, success) {
		t.Error("always policy skipped a success")
	}
	if shouldNotifyChannels(never, failed) {
		t.Error("never policy notified")
	}
	if shouldNotifyChannels(always, &store.Run{Status: store.RunRunning}) {
		t.Error("a running run must not notify")
	}
}
