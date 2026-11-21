# --- Build stage ---
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

# Package sources. Override them to build behind a mirror.
ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
ARG GOPROXY=https://proxy.golang.org,direct

RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_MIRROR}|" /etc/apk/repositories && \
    apk add --no-cache git

WORKDIR /src/server

# Cache dependencies
COPY server/go.mod server/go.sum ./
RUN go mod download

# Copy server source
COPY server/ ./

# Build all binaries in one go invocation so shared packages compile once and in
# parallel. The Go build cache lives in a BuildKit cache mount, so it persists
# across builds on the same builder even though changes to server/ sources or the
# VERSION build-arg invalidate this layer. Modules stay in the go mod download
# layer above (no cache mount there): GHA layer caching in the release workflow
# does not save cache mounts, so mounting the module cache would make CI
# re-download every module on each run.
#
# One -ldflags for all binaries: -X is a no-op for binaries that don't declare
# main.version / main.commit / main.date (only cmd/server and cmd/multica do).
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o bin/ \
      ./cmd/server ./cmd/multica ./cmd/migrate ./cmd/maintenance \
      ./cmd/backfill_task_usage_hourly ./cmd/backfill_codex_usage_cache \
      ./cmd/agent_secrets ./cmd/rekey_secrets ./cmd/reset_two_factor

# --- Runtime stage ---
FROM alpine:3.24

ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_MIRROR}|" /etc/apk/repositories && \
    apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /src/server/bin/server .
COPY --from=builder /src/server/bin/multica .
COPY --from=builder /src/server/bin/migrate .
COPY --from=builder /src/server/bin/maintenance .
COPY --from=builder /src/server/bin/backfill_task_usage_hourly .
COPY --from=builder /src/server/bin/backfill_codex_usage_cache .
COPY --from=builder /src/server/bin/agent_secrets .
COPY --from=builder /src/server/bin/rekey_secrets .
COPY --from=builder /src/server/bin/reset_two_factor .
COPY server/migrations/ ./migrations/
COPY LICENSE NOTICE ./
# /app is the server root (/app/server is the server binary), so the ee
# LICENSE sits at ee/LICENSE, as it does under server/ in the repository.
COPY server/ee/LICENSE ./ee/LICENSE
COPY docker/entrypoint.sh .
RUN sed -i 's/\r$//' entrypoint.sh && chmod +x entrypoint.sh

# Run unprivileged. /app/data/uploads is created here so a fresh named volume
# mounted over it inherits this owner; a volume created by an earlier root image
# needs `chown -R 10001:10001` once.
RUN addgroup -S -g 10001 multica && adduser -S -u 10001 -G multica multica \
    && mkdir -p /app/data/uploads && chown -R multica:multica /app
USER multica

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s \
    CMD wget -q -T 3 -O /dev/null "http://127.0.0.1:${PORT:-8080}/health" || exit 1

ENTRYPOINT ["./entrypoint.sh"]
