#!/bin/sh
# Container entrypoint: optionally drop to PUID:PGID so the data volume and the
# mounted sync paths keep sane ownership, then start the server.
set -e

PUID="${PUID:-0}"
PGID="${PGID:-0}"

if [ "$(id -u)" = "0" ] && [ "$PUID" != "0" ]; then
    if ! getent group "$PGID" >/dev/null 2>&1; then
        addgroup -g "$PGID" -S app
    fi
    if ! getent passwd "$PUID" >/dev/null 2>&1; then
        adduser -u "$PUID" -S -G "$(getent group "$PGID" | cut -d: -f1)" -h /data app
    fi
    chown -R "$PUID:$PGID" /data
    exec su-exec "$PUID:$PGID" /usr/local/bin/filebasement "$@"
fi

exec /usr/local/bin/filebasement "$@"
