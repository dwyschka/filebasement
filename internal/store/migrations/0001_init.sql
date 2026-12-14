-- Initial schema for Filebasement.
PRAGMA foreign_keys = ON;

CREATE TABLE users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    name          TEXT NOT NULL,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL DEFAULT 'viewer',      -- admin | operator | viewer
    is_active     INTEGER NOT NULL DEFAULT 1,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    last_login_at TEXT
);

CREATE TABLE sessions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   TEXT NOT NULL UNIQUE,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token   TEXT NOT NULL,
    ip           TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    expires_at   TEXT NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE remotes (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    host        TEXT NOT NULL,
    port        INTEGER NOT NULL DEFAULT 22,
    username    TEXT NOT NULL,
    auth_type   TEXT NOT NULL DEFAULT 'key',           -- key | password | agent
    private_key TEXT NOT NULL DEFAULT '',              -- sealed
    password    TEXT NOT NULL DEFAULT '',              -- sealed
    path        TEXT NOT NULL DEFAULT '',              -- base path on the host
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    created_by  INTEGER REFERENCES users(id) ON DELETE SET NULL
);

CREATE TABLE sync_jobs (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    name                   TEXT NOT NULL,
    description            TEXT NOT NULL DEFAULT '',
    source_type            TEXT NOT NULL DEFAULT 'remote', -- local | remote
    source_remote_id       INTEGER REFERENCES remotes(id) ON DELETE SET NULL,
    source_path            TEXT NOT NULL,
    destination_type       TEXT NOT NULL DEFAULT 'local',
    destination_remote_id  INTEGER REFERENCES remotes(id) ON DELETE SET NULL,
    destination_path       TEXT NOT NULL,
    enabled                INTEGER NOT NULL DEFAULT 1,
    dry_run                INTEGER NOT NULL DEFAULT 0,
    archive                INTEGER NOT NULL DEFAULT 1,
    delete_extra           INTEGER NOT NULL DEFAULT 0,
    compress               INTEGER NOT NULL DEFAULT 1,
    checksum               INTEGER NOT NULL DEFAULT 0,
    bandwidth_limit_kb     INTEGER NOT NULL DEFAULT 0,
    exclude_patterns       TEXT NOT NULL DEFAULT '',
    extra_args             TEXT NOT NULL DEFAULT '',
    notification_trigger   TEXT NOT NULL DEFAULT 'failure', -- always | failure | never
    notification_selection TEXT NOT NULL DEFAULT 'all',     -- all | selected
    webhook_token          TEXT NOT NULL UNIQUE,
    last_run_at            TEXT,
    created_at             TEXT NOT NULL,
    updated_at             TEXT NOT NULL,
    created_by             INTEGER REFERENCES users(id) ON DELETE SET NULL
);

CREATE TABLE schedules (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_job_id INTEGER NOT NULL REFERENCES sync_jobs(id) ON DELETE CASCADE,
    name        TEXT NOT NULL DEFAULT 'Schedule',
    cron        TEXT NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    created_by  INTEGER REFERENCES users(id) ON DELETE SET NULL
);
CREATE INDEX schedules_job ON schedules(sync_job_id);

CREATE TABLE runs (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_job_id         INTEGER NOT NULL REFERENCES sync_jobs(id) ON DELETE CASCADE,
    schedule_id         INTEGER REFERENCES schedules(id) ON DELETE SET NULL,
    trigger             TEXT NOT NULL,                 -- manual | schedule | webhook | api
    status              TEXT NOT NULL,                 -- queued | running | success | failed | cancelled
    dry_run             INTEGER NOT NULL DEFAULT 0,
    triggered_by_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    triggered_by_label  TEXT NOT NULL DEFAULT '',
    command             TEXT NOT NULL DEFAULT '',
    queued_at           TEXT NOT NULL,
    started_at          TEXT,
    finished_at         TEXT,
    duration_ms         INTEGER NOT NULL DEFAULT 0,
    exit_code           INTEGER,
    files_transferred   INTEGER NOT NULL DEFAULT 0,
    bytes_transferred   INTEGER NOT NULL DEFAULT 0,
    error_message       TEXT NOT NULL DEFAULT '',
    log                 TEXT NOT NULL DEFAULT ''
);
CREATE INDEX runs_job ON runs(sync_job_id, id DESC);
CREATE INDEX runs_status ON runs(status);

CREATE TABLE webhooks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL,
    url        TEXT NOT NULL,
    secret     TEXT NOT NULL DEFAULT '',
    events     TEXT NOT NULL DEFAULT '',               -- comma separated
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE notification_channels (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL,
    type       TEXT NOT NULL,                          -- email | slack | discord | telegram | gotify | webhook
    config     TEXT NOT NULL DEFAULT '{}',             -- JSON, secrets sealed
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE sync_job_channels (
    sync_job_id INTEGER NOT NULL REFERENCES sync_jobs(id) ON DELETE CASCADE,
    channel_id  INTEGER NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
    PRIMARY KEY (sync_job_id, channel_id)
);

CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    last_used_at TEXT,
    expires_at   TEXT,
    created_at   TEXT NOT NULL
);

CREATE TABLE audit_logs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    actor       TEXT NOT NULL DEFAULT '',              -- email or "system" / "webhook"
    action      TEXT NOT NULL,                         -- sync_job.update, run.trigger, auth.login ... 
    entity_type TEXT NOT NULL DEFAULT '',
    entity_id   TEXT NOT NULL DEFAULT '',
    summary     TEXT NOT NULL DEFAULT '',
    metadata    TEXT NOT NULL DEFAULT '',
    ip          TEXT NOT NULL DEFAULT '',
    user_agent  TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL
);
CREATE INDEX audit_logs_created ON audit_logs(id DESC);
CREATE INDEX audit_logs_entity ON audit_logs(entity_type, entity_id);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
