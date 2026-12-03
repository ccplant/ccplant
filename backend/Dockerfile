# syntax=docker/dockerfile:1.7

# Build stage
FROM golang:1.26-bookworm AS builder

ARG RELEASE_VERSION=dev

# go-libsql links a precompiled native library into ccplant-server.
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates git gcc libc6-dev && \
    rm -rf /var/lib/apt/lists/*

# Set working directory
WORKDIR /app

# Copy go mod and sum files
COPY go.mod go.sum ./

# Download dependencies
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# Copy source code
COPY . .

# Build the pure-Go CLI and the CGO-backed API server independently.
# Go 1.26.11+ rejects the LLVM bitcode sections in go-libsql's current
# precompiled archive (upstream issue #93). Prepare and build under the same
# module-cache mount so an unmodified cached archive cannot shadow the fix.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    ./scripts/prepare-go-libsql.sh && \
    CGO_ENABLED=0 go build -ldflags="-s -w -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Version=${RELEASE_VERSION} -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Distribution=container" -o bin/ccplant ./cmd/ccplant && \
    CGO_ENABLED=1 go build -ldflags="-s -w -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Version=${RELEASE_VERSION} -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Distribution=container" -o bin/ccplant-server ./cmd/ccplant-server

# Extract the standalone Codex binary from the official npm package. Keeping
# Node.js and npm in this throwaway stage lets the API image contain Codex only.
FROM node:22-bookworm-slim AS codex

ARG CODEX_VERSION=latest

RUN npm install --global "@openai/codex@${CODEX_VERSION}" && \
    codex_binary="$(find /usr/local/lib/node_modules/@openai/codex/node_modules/@openai \
      -type f -path '*/vendor/*/bin/codex' -print -quit)" && \
    test -n "$codex_binary" && \
    cp "$codex_binary" /codex && \
    chmod +x /codex

# Lightweight runtime for control-plane API and background worker deployments.
# Kubernetes session managers also use this image to supply the CLI to agents.
FROM debian:bookworm-slim AS api

ARG RELEASE_VERSION=dev

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl tini tzdata && \
    rm -rf /var/lib/apt/lists/* && \
    /usr/bin/tini --version && \
    runtime_group="$(awk -F: '$3 == 999 { print $1; exit }' /etc/group)" && \
    if [ -z "$runtime_group" ]; then groupadd --gid 999 agentapi; runtime_group=agentapi; fi && \
    useradd --uid 999 --gid "$runtime_group" --home-dir /home/agentapi --no-create-home --shell /usr/sbin/nologin agentapi && \
    mkdir -p /home/agentapi /home/agentapi/workdir && \
    chown -R 999:999 /home/agentapi

COPY --from=builder /app/bin/ccplant /usr/local/bin/ccplant
COPY --from=builder /app/bin/ccplant-server /usr/local/bin/ccplant-server
COPY --from=codex /codex /usr/local/bin/codex

USER 999:999
WORKDIR /home/agentapi/workdir
ENV HOME=/home/agentapi \
    AGENTAPI_SESSION_MANAGER_CURRENT_VERSION=${RELEASE_VERSION}

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD curl --fail --silent --max-time 2 http://127.0.0.1:8080/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/ccplant-server"]

# Compatibility runtime for Docker Compose and local process sessions.
# Kubernetes managers use the api target and inject its CLI into ccplant-agent.
FROM ghcr.io/ccplant/ccplant-agent:assets-ce09c6ee4aaafad5d9ad6a933def96ce AS runtime
COPY --from=builder /app/bin/ccplant /opt/ccplant/bin/ccplant
COPY --from=builder /app/bin/ccplant-server /opt/ccplant/bin/ccplant-server
