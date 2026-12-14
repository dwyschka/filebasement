// Filebasement is a self-hosted management UI for rsync: preconfigured jobs,
// schedules, webhooks, runs with live logs, users and an activity log — all in
// one static binary with SQLite underneath.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/filebasement/filebasement/internal/config"
	"github.com/filebasement/filebasement/internal/crypt"
	"github.com/filebasement/filebasement/internal/engine"
	"github.com/filebasement/filebasement/internal/store"
	"github.com/filebasement/filebasement/internal/web"
)

// version is injected at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(version)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel(os.Getenv("LOG_LEVEL")),
	}))
	slog.SetDefault(logger)

	if !rsyncAvailable(cfg.RsyncBin) {
		logger.Warn("rsync was not found on PATH; runs will fail until it is installed", "binary", cfg.RsyncBin)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	box, err := crypt.New(cfg.AppKey)
	if err != nil {
		return err
	}

	eng := engine.New(st, cfg, box, logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := seedAdmin(ctx, cfg, st, logger); err != nil {
		return err
	}

	eng.Start(ctx)

	handler := web.New(cfg, st, eng, box, logger)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler.Handler(),
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("filebasement listening", "addr", cfg.Addr, "version", version, "data", cfg.DataDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	// Give running rsync processes a moment to be interrupted cleanly.
	time.Sleep(200 * time.Millisecond)
	return nil
}

// seedAdmin creates the first administrator from ADMIN_EMAIL / ADMIN_PASSWORD
// so the instance can be provisioned without the setup wizard.
func seedAdmin(ctx context.Context, cfg *config.Config, st *store.Store, logger *slog.Logger) error {
	if cfg.AdminEmail == "" || cfg.AdminPassword == "" {
		return nil
	}
	if _, err := st.UserByEmail(ctx, cfg.AdminEmail); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if len(cfg.AdminPassword) < 8 {
		return errors.New("ADMIN_PASSWORD must be at least 8 characters")
	}
	name := cfg.AdminName
	if strings.TrimSpace(name) == "" {
		name = "Administrator"
	}
	user, err := st.CreateUser(ctx, name, cfg.AdminEmail, cfg.AdminPassword, store.RoleAdmin)
	if err != nil {
		return err
	}
	logger.Info("created the administrator from the environment", "email", user.Email)
	return nil
}

// rsyncAvailable reports whether the configured rsync binary can be executed.
func rsyncAvailable(bin string) bool {
	if strings.Contains(bin, "/") {
		info, err := os.Stat(bin)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(bin)
	return err == nil
}

func logLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
