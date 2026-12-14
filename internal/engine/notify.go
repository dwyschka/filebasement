package engine

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/filebasement/filebasement/internal/store"
)

// notifier consumes finished runs and fans them out to channels and webhooks.
func (e *Engine) notifier(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case runID := <-e.notify:
			e.deliver(ctx, runID)
		}
	}
}

func (e *Engine) deliver(ctx context.Context, runID int64) {
	run, err := e.Store.RunByID(ctx, runID)
	if err != nil {
		e.Log.Warn("notify: load run", "run", runID, "error", err)
		return
	}
	job, err := e.Store.SyncJobByID(ctx, run.SyncJobID)
	if err != nil {
		return
	}

	event := "run.failed"
	if run.Status == store.RunSuccess {
		event = "run.success"
	}
	if run.Status == store.RunCancelled {
		event = "run.cancelled"
	}
	e.dispatchWebhooks(ctx, job, run, event)

	if !shouldNotifyChannels(job, run) {
		return
	}

	subject := fmt.Sprintf("%s: %s", e.Cfg.AppName, strings.ToUpper(run.Status))
	body := renderRunMessage(job, run)

	channels := job.Channels
	if job.NotificationSelection == "all" {
		all, err := e.Store.ListChannels(ctx)
		if err != nil {
			e.Log.Warn("notify: list channels", "error", err)
			return
		}
		channels = all
	}

	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		if err := e.SendChannel(ctx, ch, subject, body); err != nil {
			e.Log.Warn("notification failed", "channel", ch.Name, "type", ch.Type, "error", err)
		} else {
			e.Log.Info("notification sent", "channel", ch.Name, "run", run.ID)
		}
	}
}

func shouldNotifyChannels(job *store.SyncJob, run *store.Run) bool {
	if run.Status == store.RunQueued || run.Status == store.RunRunning {
		return false
	}
	switch job.NotificationTrigger {
	case "never":
		return false
	case "always":
		return true
	default: // failure
		return run.Status != store.RunSuccess
	}
}

func renderRunMessage(job *store.SyncJob, run *store.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", job.Name, run.Status)
	fmt.Fprintf(&b, "Run #%d (%s)\n", run.ID, run.Trigger)
	fmt.Fprintf(&b, "From: %s\n", job.SourceLabel())
	fmt.Fprintf(&b, "To:   %s\n", job.DestinationLabel())
	if !run.StartedAt.IsZero() && !run.FinishedAt.IsZero() {
		fmt.Fprintf(&b, "Took: %s\n", run.FinishedAt.Sub(run.StartedAt).Round(time.Second))
	}
	fmt.Fprintf(&b, "Files: %d · Size: %s\n", run.FilesTransferred, humanBytes(run.BytesTransferred))
	if run.ErrorMessage != "" {
		fmt.Fprintf(&b, "Error: %s\n", run.ErrorMessage)
	}
	return b.String()
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// webhookPayload is the JSON body posted to configured webhooks.
type webhookPayload struct {
	Event string      `json:"event"`
	App   string      `json:"app"`
	Run   *runPayload `json:"run"`
	Job   jobPayload  `json:"job"`
}

type runPayload struct {
	ID               int64  `json:"id"`
	Status           string `json:"status"`
	Trigger          string `json:"trigger"`
	TriggeredBy      string `json:"triggered_by"`
	DryRun           bool   `json:"dry_run"`
	StartedAt        string `json:"started_at,omitempty"`
	FinishedAt       string `json:"finished_at,omitempty"`
	DurationMS       int64  `json:"duration_ms"`
	FilesTransferred int64  `json:"files_transferred"`
	BytesTransferred int64  `json:"bytes_transferred"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Error            string `json:"error,omitempty"`
}

type jobPayload struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

func newWebhookPayload(appName string, job *store.SyncJob, run *store.Run, event string) webhookPayload {
	return webhookPayload{
		Event: event,
		App:   appName,
		Run: &runPayload{
			ID:               run.ID,
			Status:           run.Status,
			Trigger:          run.Trigger,
			TriggeredBy:      run.TriggeredByLabel,
			DryRun:           run.DryRun,
			StartedAt:        store.FormatTime(run.StartedAt),
			FinishedAt:       store.FormatTime(run.FinishedAt),
			DurationMS:       run.DurationMS,
			FilesTransferred: run.FilesTransferred,
			BytesTransferred: run.BytesTransferred,
			ExitCode:         run.ExitCode,
			Error:            run.ErrorMessage,
		},
		Job: jobPayload{ID: job.ID, Name: job.Name, Source: job.SourceLabel(), Destination: job.DestinationLabel()},
	}
}

// dispatchWebhooks posts an event to every webhook subscribed to it.
func (e *Engine) dispatchWebhooks(ctx context.Context, job *store.SyncJob, run *store.Run, event string) {
	hooks, err := e.Store.EnabledWebhooks(ctx)
	if err != nil {
		e.Log.Warn("webhooks: list", "error", err)
		return
	}
	for _, hook := range hooks {
		if !hookWants(hook, event) {
			continue
		}
		payload := newWebhookPayload(e.Cfg.AppName, job, run, event)
		go func(hook *store.Webhook) {
			if err := e.PostWebhook(context.WithoutCancel(ctx), hook, payload); err != nil {
				e.Log.Warn("webhook delivery failed", "webhook", hook.Name, "event", event, "error", err)
				return
			}
			e.Log.Info("webhook delivered", "webhook", hook.Name, "event", event)
		}(hook)
	}
}

func hookWants(hook *store.Webhook, event string) bool {
	for _, e := range hook.Events {
		if e == event {
			return true
		}
		if e == "run.failed" && event == "run.cancelled" {
			return true
		}
	}
	return false
}

// PostWebhook delivers one webhook payload synchronously.
func (e *Engine) PostWebhook(ctx context.Context, hook *store.Webhook, payload webhookPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", e.Cfg.AppName+"/"+e.Cfg.Version)
	req.Header.Set("X-Filebasement-Event", payload.Event)
	if hook.Secret != "" {
		mac := hmac.New(sha256.New, []byte(hook.Secret))
		mac.Write(body)
		req.Header.Set("X-Filebasement-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("endpoint answered %s", resp.Status)
	}
	return nil
}

// PostWebhookTest sends a sample event so an administrator can verify the
// endpoint and its signature without waiting for a real run.
func (e *Engine) PostWebhookTest(ctx context.Context, hook *store.Webhook) error {
	job := &store.SyncJob{
		Name: "Example job", SourceType: "remote", SourceRemoteName: "vps", SourcePath: "/srv/www",
		DestinationType: "local", DestinationPath: "/backup/www",
	}
	run := &store.Run{
		ID: 0, Status: store.RunSuccess, Trigger: store.TriggerManual, TriggeredByLabel: "Test",
		FilesTransferred: 42, BytesTransferred: 1048576, DurationMS: 1500,
	}
	return e.PostWebhook(ctx, hook, newWebhookPayload(e.Cfg.AppName, job, run, "test"))
}

// SendChannel delivers a message through one notification channel.
func (e *Engine) SendChannel(ctx context.Context, ch *store.NotificationChannel, subject, body string) error {
	secret := ""
	if ch.Config.Secret != "" {
		opened, err := e.Box.Open(ch.Config.Secret)
		if err != nil {
			return errors.New("the stored credential cannot be decrypted, re-enter it")
		}
		secret = opened
	}

	switch ch.Type {
	case "slack":
		return e.postJSON(ctx, ch.Config.URL, "", map[string]any{"text": subject + "\n" + body})
	case "discord":
		return e.postJSON(ctx, ch.Config.URL, "", map[string]any{"content": "**" + subject + "**\n```\n" + body + "```"})
	case "webhook":
		return e.postJSON(ctx, ch.Config.URL, secret, map[string]any{"title": subject, "message": body})
	case "gotify":
		url := strings.TrimRight(ch.Config.URL, "/") + "/message?token=" + secret
		priority := ch.Config.Priority
		if priority == 0 {
			priority = 5
		}
		return e.postJSON(ctx, url, "", map[string]any{"title": subject, "message": body, "priority": priority})
	case "ntfy":
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.Config.URL, strings.NewReader(subject+"\n"+body))
		if err != nil {
			return err
		}
		req.Header.Set("Title", subject)
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		return e.do(req)
	case "telegram":
		if ch.Config.ChatID == "" {
			return errors.New("no chat id configured")
		}
		url := "https://api.telegram.org/bot" + secret + "/sendMessage"
		return e.postJSON(ctx, url, "", map[string]any{"chat_id": ch.Config.ChatID, "text": subject + "\n" + body})
	case "email":
		return e.sendMail(ctx, ch.Config.Recipient, subject, body)
	}
	return fmt.Errorf("unsupported channel type %q", ch.Type)
}

func (e *Engine) postJSON(ctx context.Context, url, bearer string, payload any) error {
	if strings.TrimSpace(url) == "" {
		return errors.New("no url configured")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", e.Cfg.AppName+"/"+e.Cfg.Version)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return e.do(req)
}

func (e *Engine) do(req *http.Request) error {
	resp, err := e.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("endpoint answered %s: %s", resp.Status, strings.TrimSpace(string(out)))
	}
	return nil
}

// SMTPSettings is the mail relay configured in the application settings.
type SMTPSettings struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	TLS      string
}

// SMTPOptions reads and decrypts the mail settings.
func (e *Engine) SMTPOptions(ctx context.Context) (*SMTPSettings, error) {
	host := e.Store.Setting(ctx, "smtp_host", "")
	from := e.Store.Setting(ctx, "smtp_from", "")
	if host == "" || from == "" {
		return nil, errors.New("set the SMTP host and sender address in the application settings first")
	}
	port, _ := strconv.Atoi(e.Store.Setting(ctx, "smtp_port", "587"))
	if port == 0 {
		port = 587
	}
	password := ""
	if sealed := e.Store.Setting(ctx, "smtp_password", ""); sealed != "" {
		opened, err := e.Box.Open(sealed)
		if err != nil {
			return nil, errors.New("the stored SMTP password cannot be decrypted, re-enter it")
		}
		password = opened
	}
	return &SMTPSettings{
		Host:     host,
		Port:     port,
		Username: e.Store.Setting(ctx, "smtp_username", ""),
		Password: password,
		From:     from,
		TLS:      e.Store.Setting(ctx, "smtp_tls", "starttls"),
	}, nil
}

func (e *Engine) sendMail(ctx context.Context, recipient, subject, body string) error {
	if strings.TrimSpace(recipient) == "" {
		return errors.New("no recipient configured")
	}
	opts, err := e.SMTPOptions(ctx)
	if err != nil {
		return err
	}

	headers := map[string]string{
		"From":         opts.From,
		"To":           recipient,
		"Subject":      subject,
		"MIME-Version": "1.0",
		"Content-Type": "text/plain; charset=utf-8",
		"Date":         time.Now().Format(time.RFC1123Z),
	}
	var msg strings.Builder
	for k, v := range headers {
		fmt.Fprintf(&msg, "%s: %s\r\n", k, v)
	}
	msg.WriteString("\r\n")
	msg.WriteString(body)

	addr := fmt.Sprintf("%s:%d", opts.Host, opts.Port)
	var auth smtp.Auth
	if opts.Username != "" {
		auth = smtp.PlainAuth("", opts.Username, opts.Password, opts.Host)
	}

	switch opts.TLS {
	case "none":
		return smtp.SendMail(addr, auth, opts.From, []string{recipient}, []byte(msg.String()))
	case "tls":
		return sendMailTLS(addr, opts.Host, auth, opts.From, recipient, msg.String())
	default:
		// Opportunistic STARTTLS through the standard library.
		return smtp.SendMail(addr, auth, opts.From, []string{recipient}, []byte(msg.String()))
	}
}

func sendMailTLS(addr, host string, auth smtp.Auth, from, to, msg string) error {
	conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if auth != nil {
		if err := client.Auth(auth); err != nil {
			return err
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}
