// Package config resolves the application configuration from the environment
// and from the data directory.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds every knob the application reads at start-up.
type Config struct {
	AppName string
	AppURL  string
	Addr    string

	DataDir string
	DBPath  string
	LogDir  string

	// AppKey encrypts the credentials stored for remote hosts.
	AppKey []byte

	SessionTTL    time.Duration
	SecureCookies bool

	RsyncBin   string
	SshBin     string
	BashBin    string
	SshpassBin string

	SchedulerEnabled  bool
	MaxConcurrentRuns int
	RunLogLimit       int

	// MCPEnabled exposes the Model Context Protocol endpoint at /mcp.
	MCPEnabled bool

	// PostScriptTimeout caps how long a job's post-sync script may run.
	PostScriptTimeout time.Duration

	AdminEmail    string
	AdminPassword string
	AdminName     string

	Version string
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return n
}

// Load reads the environment and prepares the data directory.
func Load(version string) (*Config, error) {
	dataDir := env("DATA_DIR", "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o750); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}

	key, err := loadAppKey(dataDir)
	if err != nil {
		return nil, err
	}

	port := env("PORT", "8080")
	addr := env("LISTEN_ADDR", ":"+port)

	cfg := &Config{
		AppName:           env("APP_NAME", "Filebasement"),
		AppURL:            strings.TrimRight(env("APP_URL", ""), "/"),
		Addr:              addr,
		DataDir:           dataDir,
		DBPath:            env("DB_PATH", filepath.Join(dataDir, "filebasement.sqlite")),
		LogDir:            logDir,
		AppKey:            key,
		SessionTTL:        time.Duration(envInt("SESSION_TTL_HOURS", 24*30)) * time.Hour,
		SecureCookies:     envBool("SECURE_COOKIES", false),
		RsyncBin:          env("RSYNC_BIN", "rsync"),
		SshBin:            env("SSH_BIN", "ssh"),
		BashBin:           env("BASH_BIN", "sh"),
		SshpassBin:        env("SSHPASS_BIN", "sshpass"),
		SchedulerEnabled:  envBool("SCHEDULER_ENABLED", true),
		MaxConcurrentRuns: envInt("MAX_CONCURRENT_RUNS", 2),
		RunLogLimit:       envInt("RUN_LOG_LIMIT_BYTES", 512*1024),
		MCPEnabled:        envBool("MCP_ENABLED", true),
		PostScriptTimeout: time.Duration(envInt("POST_SCRIPT_TIMEOUT_SECONDS", 300)) * time.Second,
		AdminEmail:        env("ADMIN_EMAIL", ""),
		AdminPassword:     env("ADMIN_PASSWORD", ""),
		AdminName:         env("ADMIN_NAME", "Administrator"),
		Version:           version,
	}

	if cfg.MaxConcurrentRuns < 1 {
		cfg.MaxConcurrentRuns = 1
	}
	if cfg.RunLogLimit < 4096 {
		cfg.RunLogLimit = 4096
	}
	if cfg.PostScriptTimeout <= 0 {
		cfg.PostScriptTimeout = 5 * time.Minute
	}

	return cfg, nil
}

// loadAppKey returns the 32-byte key that seals remote credentials. It comes
// from APP_KEY when set, otherwise from $DATA_DIR/app.key, which is created on
// first start.
func loadAppKey(dataDir string) ([]byte, error) {
	if raw := os.Getenv("APP_KEY"); raw != "" {
		if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
		if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
		if len(raw) == 32 {
			return []byte(raw), nil
		}
		return nil, fmt.Errorf("APP_KEY must be 32 bytes, base64 or hex encoded")
	}

	path := filepath.Join(dataDir, "app.key")
	if data, err := os.ReadFile(path); err == nil {
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data))); err == nil && len(b) == 32 {
			return b, nil
		}
		return nil, fmt.Errorf("app key at %s is not a valid base64 32-byte key", path)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate app key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key)
	if err := os.WriteFile(path, []byte(encoded+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("write app key: %w", err)
	}
	return key, nil
}
