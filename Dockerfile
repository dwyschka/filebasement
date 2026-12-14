# syntax=docker/dockerfile:1

# --- build -------------------------------------------------------------------
FROM golang:1.25-alpine AS build

WORKDIR /src

# Cache the module download separately from the source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/filebasement .

# --- runtime -----------------------------------------------------------------
FROM alpine:3.21

# rsync drives the transfers; openssh-client provides ssh and known_hosts;
# sshpass enables password authentication; tini reaps rsync children.
RUN apk add --no-cache \
        rsync \
        openssh-client \
        sshpass \
        ca-certificates \
        tzdata \
        tini \
        su-exec

COPY --from=build /out/filebasement /usr/local/bin/filebasement
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

ENV DATA_DIR=/data \
    PORT=8080 \
    LOG_LEVEL=info

WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- "http://127.0.0.1:${PORT}/healthz" >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/sbin/tini", "--", "/usr/local/bin/entrypoint.sh"]
CMD []
