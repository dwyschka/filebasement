# Filebasement

A self-hosted **management UI for rsync**: describe your transfers once, then start
them by hand, on a cron schedule, through a per-job webhook or through the REST API —
with live logs, run history, notifications and an activity log that records which
account did what.

One static Go binary. SQLite underneath. No Node, no PHP, no external database.

```
┌────────────┐   rsync over ssh   ┌──────────────┐
│  remote A  │ ◀────────────────▶ │ Filebasement │
└────────────┘   (pull / push)    └──────┬───────┘
                                         │
                              SQLite · schedules · webhooks
```

## Features

- **Sync jobs** — source and destination are either a local path or an SSH remote,
  with archive/compress/checksum/delete, bandwidth limit, exclusion patterns and
  extra rsync arguments. The exact command is previewed in the UI.
- **Remotes** — reusable SSH endpoints (private key, password via `sshpass`, or the
  ambient ssh agent). Credentials are sealed with AES-256-GCM.
- **Three ways to start a run** — the button in the UI, cron schedules (several per
  job) and `POST /api/webhooks/{token}`. Every run is queued and executed by a
  worker pool with a configurable concurrency.
- **Live logs** — rsync output streams into the run page while it is running, is
  stored in the database and also written to `$DATA_DIR/logs/run-<id>.log`.
- **History and dashboard** — success rate, transferred volume, 14-day activity
  chart, latest runs, per-job last status.
- **Notifications** — Slack, Discord, Telegram, Gotify, ntfy, email (SMTP) or a
  generic webhook; per job you choose "always", "on failure" or "never".
- **Outgoing webhooks** — HMAC-SHA256 signed JSON for `run.queued`, `run.started`,
  `run.success`, `run.failed`.
- **Users and roles** — `admin`, `operator`, `viewer`; session cookies, CSRF
  protection, bcrypt hashes.
- **Activity log** — every action stored with the account, IP and user agent:
  sign-ins, job edits, triggers, cancellations, webhook and channel changes.
- **Post-sync hooks** — a shell script per job that runs after the transfer
  (on success, on failure or always), with the run's numbers and paths in its
  environment; its output lands in the run log.
- **REST API** — bearer tokens (stored hashed) for jobs, runs and triggers.
- **MCP server** — `/mcp` speaks the Model Context Protocol over HTTP with the same
  tokens, so Claude Code and other agents can inspect and trigger syncs directly.

## Quick start

```bash
docker run -d --name filebasement \
  -p 8080:8080 \
  -v ./data:/data \
  -v /srv/data:/srv/data \
  ghcr.io/dwyschka/filebasement:latest
```

Open <http://localhost:8080> and create the first administrator. To skip the wizard,
set `ADMIN_EMAIL` and `ADMIN_PASSWORD`.

The container starts as root, then drops to `PUID:PGID` (default 0 = stay root)
after chowning `/data`, so mounted sync paths keep the ownership you expect:

```bash
docker run -d --name filebasement -p 8080:8080 \
  -e PUID=1000 -e PGID=1000 \
  -v ./data:/data -v /srv/data:/srv/data \
  ghcr.io/dwyschka/filebasement:latest
```

With Compose:

```bash
cp .env.example .env    # optional
docker compose up -d
```

From source:

```bash
make build            # bin/filebasement
DATA_DIR=./data PORT=8080 ./bin/filebasement
```

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `APP_NAME` | `Filebasement` | Shown in the UI, in mails and in webhook payloads |
| `APP_URL` | _(request host)_ | Base URL used in notification links |
| `PORT` / `LISTEN_ADDR` | `8080` / `:8080` | HTTP listener |
| `DATA_DIR` | `data` | Database, `app.key`, `known_hosts`, ssh keys, run logs |
| `DB_PATH` | `$DATA_DIR/filebasement.sqlite` | SQLite file |
| `APP_KEY` | generated | 32-byte key (base64/hex) that seals stored credentials |
| `SESSION_TTL_HOURS` | `720` | Browser session lifetime |
| `SECURE_COOKIES` | `false` | Set `true` behind HTTPS |
| `RSYNC_BIN` / `SSH_BIN` / `SSHPASS_BIN` | `rsync` / `ssh` / `sshpass` | Binaries to call |
| `MAX_CONCURRENT_RUNS` | `2` | Parallel rsync processes |
| `SCHEDULER_ENABLED` | `true` | Run the cron scheduler inside this process |
| `POST_SCRIPT_TIMEOUT_SECONDS` | `300` | How long a job's post-sync script may run |
| `BASH_BIN` | `sh` | Shell that runs the post-sync scripts |
| `MCP_ENABLED` | `true` | Serve the MCP endpoint at `/mcp` |
| `RUN_LOG_LIMIT_BYTES` | `524288` | Cap for the log kept in the database |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` / `ADMIN_NAME` | — | Seed the first administrator |
| `PUID` / `PGID` | `0` | In the container: drop to this uid/gid and chown `/data` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

Schedules are evaluated in the container's timezone (`TZ`).

## Concepts

| Entity | Meaning |
| --- | --- |
| **Remote** | SSH endpoint: host, port, user, credential, optional base path |
| **Sync job** | One rsync transfer: source, destination, options, notification policy, webhook token |
| **Schedule** | Cron expression attached to a job (five fields, e.g. `0 3 * * *`) |
| **Run** | One execution: trigger, status, exit code, files, bytes, duration, log |
| **Notification channel** | Where results are sent |
| **Webhook** | Outbound signed HTTP call per event |
| **Activity log** | Who did what, when, from which address |

A job may have at most one **remote** side: `local → remote` (push),
`remote → local` (pull) or `local → local`. Remote-to-remote transfers are rejected,
because rsync would have to run ssh on the intermediate host.

## Triggers

Manual — the *Run now* button (or *Dry run* for a simulation).

Schedule — add one or more cron expressions on the job page:

```
0 3 * * *      every night at 03:00
*/15 * * * *   every 15 minutes
0 4 * * 0      Sundays at 04:00
```

Webhook — every job owns an unguessable URL:

```bash
curl -X POST http://localhost:8080/api/webhooks/<token> \
     -H 'Content-Type: application/json' -d '{"dry_run": true}'
```

REST API — with a token from *Configuration → API Tokens*:

```bash
curl -H "Authorization: Bearer fbt_…" http://localhost:8080/api/v1/jobs
curl -X POST -H "Authorization: Bearer fbt_…" http://localhost:8080/api/v1/jobs/1/run
curl -H "Authorization: Bearer fbt_…" "http://localhost:8080/api/v1/runs?status=failed&limit=5"
```

## MCP server

The app exposes a [Model Context Protocol](https://modelcontextprotocol.io) server at
`/mcp` on the same port. It is Streamable HTTP with JSON-RPC 2.0 and authenticates with
the same bearer tokens as the REST API, so a token inherits the role of its owner.
Set `MCP_ENABLED=false` to switch the endpoint off; it then answers `404`.

```bash
claude mcp add --transport http filebasement http://localhost:8080/mcp \
  --header "Authorization: Bearer fbt_…"
```

A JSON client can use:

```json
{
  "mcpServers": {
    "filebasement": {
      "type": "http",
      "url": "http://localhost:8080/mcp",
      "headers": { "Authorization": "Bearer fbt_…" }
    }
  }
}
```

Tools:

| Tool | Access | Purpose |
| --- | --- | --- |
| `get_overview` | read | Counts, queue state and the runs still in flight |
| `list_sync_jobs` | read | Jobs with source, destination, state and last run |
| `get_sync_job` | read | One job including schedules and recent runs |
| `list_runs` | read | Runs, filterable by job, status and limit |
| `get_run` | read | One run including its log tail |
| `list_remotes` | read | Configured SSH endpoints (never their secrets) |
| `trigger_sync` | operator | Queue a run, optionally as a dry run |
| `cancel_run` | operator | Cancel a queued or running run |

Write tools create `run.trigger` / `run.cancel` entries in the activity log with the
bearer token's owner as actor, exactly like the UI or the REST API. A stdio-only client
can bridge to the endpoint with `mcp-remote`:

```bash
npx mcp-remote http://localhost:8080/mcp --header "Authorization: Bearer fbt_…"
```


## Post-sync hooks

Every job can run one shell script after the transfer — for the steps rsync does
not do: copy the snapshot, refresh a cache, ping a healthcheck, unlock something.
Pick when it fires on the job form (*After a successful transfer*, *After every
run*, *Only when the transfer failed*); a cancelled run never triggers it.

```bash
# the script of a job, as it runs after a successful mirror
set -e
restic backup --tag sync "$FB_DESTINATION_PATH"
curl -fsS "https://hc-ping.com/$(hostname)-mirror"
```

It runs as `sh -c <script>` in `$DATA_DIR`, kills its whole process group when
`POST_SCRIPT_TIMEOUT_SECONDS` (default 300) expires, and sees the run in its
environment:

| Variable | Content |
| --- | --- |
| `FB_JOB_ID`, `FB_JOB_NAME` | The sync job |
| `FB_RUN_ID`, `FB_RUN_STATUS`, `FB_RUN_TRIGGER` | The run: `success`/`failed`, `manual`/`schedule`/`webhook`/`api` |
| `FB_DRY_RUN` | `true` when nothing was transferred |
| `FB_EXIT_CODE`, `FB_FILES`, `FB_BYTES`, `FB_DURATION_MS` | rsync's result |
| `FB_SOURCE`, `FB_DESTINATION` | Human readable ends, e.g. `vps:/var/www` |
| `FB_SOURCE_PATH`, `FB_DESTINATION_PATH` | The configured paths |
| `FB_APP_NAME`, `FB_APP_URL`, `FB_RUN_URL` | For messages and links back |
| `FB_DATA_DIR` | The data directory |

Its output is appended to the run log between a `--- post-sync script ... ---`
header and footer with the exit code, and is included in the log file under
`$DATA_DIR/logs`. **A non-zero exit marks the run as failed**, even when rsync
succeeded, so a broken follow-up step is as visible as a broken transfer. The
script is stored in the database like every other job field and is visible to
anyone allowed to edit the job — keep secrets in the environment or on disk.

## How a run is executed

1. The trigger creates a queued run and hands it to the worker pool.
2. The engine builds the command, e.g.

   ```
   rsync --stats --out-format=%i %n%L --archive --compress --delete \
         -e 'ssh -p 22 -o BatchMode=yes -o StrictHostKeyChecking=accept-new … -i /data/keys/…' \
         backup@10.0.0.12:/var/www/shop/ /mnt/backup/shop/
   ```

   Arguments are passed as an argv array — no shell interpolation.
3. stdout/stderr stream into the run log; progress is flushed to the database every
   three seconds.
4. The exit code and the `--stats` counters decide between success and failure; the
   run is finished, logged and announced.
5. Notifications and webhooks fire for the corresponding events.

A run can be cancelled at any time; the worker then kills the rsync process group
and records the run as cancelled.

## Coolify

`docker-compose.coolify.yml` is the variant for a Coolify *Docker Compose*
resource. It differs from the plain file in three ways: no published ports (the
service only `expose`s 8080 and Coolify's Traefik routes to it), `SECURE_COOKIES`
is on because TLS terminates in the proxy, and the magic variable
`SERVICE_FQDN_FILEBASEMENT_8080` lets Coolify create the domain, the certificate
and the proxy labels by itself. `APP_URL` is filled from `SERVICE_URL_FILEBASEMENT`,
so the links in notifications point at the public host.

1. New resource → Docker Compose, source = this repository,
   compose file location `/docker-compose.coolify.yml`.
2. Set `FILEBASEMENT_DOMAIN` (e.g. `sync.example.com`) and, if you like,
   `ADMIN_EMAIL` / `ADMIN_PASSWORD` and `PUID` / `PGID`.
3. Add a bind mount per path your jobs transfer (see the comments in the file) —
   they must match the paths you enter in the UI.
4. Deploy. `/data` is a named volume, so it lands in Coolify's volume backups.

## Building the image

`.github/workflows/build.yml` runs `go vet`, `go test -race` and builds a
multi-arch (amd64/arm64) image, publishing it to GHCR on pushes to `main` and on
tags (`v1.2.3` → `1.2.3`, `1.2`, `latest`).

Locally:

```bash
make docker            # or: docker build -t filebasement .
docker build --build-arg VERSION=$(git describe --tags) -t filebasement .
```

## Security notes

- Passwords are bcrypt hashes; sessions are random 256-bit tokens stored hashed.
- Stored SSH keys, passwords, SMTP and channel credentials are sealed with
  AES-256-GCM using `APP_KEY`; a database dump alone does not reveal them.
- The private key only touches disk (`$DATA_DIR/keys`, mode 600) while a run is in
  flight, and is never passed through a shell.
- Every state-changing form is protected by a session-bound CSRF token.
- Put Filebasement behind TLS (reverse proxy) and set `SECURE_COOKIES=true`.

## Development

```bash
make test      # go test -race ./...
make vet
make run       # local run with ./data
```

Layout:

```
main.go                     wiring, signals, seed admin
internal/config             environment handling
internal/crypt              sealing and token hashing
internal/store              SQLite, migrations, queries
internal/engine             queue, rsync execution, scheduler, notifications
internal/rsync              argv building, stats parsing, log buffering
internal/web                router, sessions, handlers, templates, static assets
```

## License

MIT
