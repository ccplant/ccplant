# syntax=docker/dockerfile:1.7

# Build stage
FROM golang:1.26-bookworm AS builder-base

ARG RELEASE_VERSION=dev

# Source retrieval is shared, while CLI and server compilation remain isolated.
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates git && \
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

FROM builder-base AS cli-builder

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -ldflags="-s -w -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Version=${RELEASE_VERSION} -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Distribution=container" -o bin/ccplant ./cmd/ccplant

FROM builder-base AS server-builder

# go-libsql links a precompiled native library into ccplant-server.
RUN apt-get update && \
    apt-get install -y --no-install-recommends gcc libc6-dev && \
    rm -rf /var/lib/apt/lists/*

# Go 1.26.11+ rejects the LLVM bitcode sections in go-libsql's current
# precompiled archive (upstream issue #93). Prepare and build under the same
# module-cache mount so an unmodified cached archive cannot shadow the fix.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    ./scripts/prepare-go-libsql.sh && \
    CGO_ENABLED=1 go build -ldflags="-s -w -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Version=${RELEASE_VERSION} -X github.com/takutakahashi/agentapi-proxy/internal/buildinfo.Distribution=container" -o bin/ccplant-server ./cmd/ccplant-server

# Extract the standalone Codex binary from the official npm package. Keeping
# Node.js and npm in this throwaway stage lets the API image contain Codex only.
FROM node:22-bookworm-slim AS codex

ARG CODEX_VERSION=0.177.3

RUN npm install --global "@openai/codex@${CODEX_VERSION}" && \
    codex_binary="$(find /usr/local/lib/node_modules/@openai/codex/node_modules/@openai \
      -type f -path '*/vendor/*/bin/codex' -print -quit)" && \
    test -n "$codex_binary" && \
    cp "$codex_binary" /codex && \
    chmod +x /codex

# Shared non-root runtime for the split API and CLI images.
FROM debian:bookworm-slim AS runtime-base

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

USER 999:999
WORKDIR /home/agentapi/workdir
ENV HOME=/home/agentapi \
    AGENTAPI_SESSION_MANAGER_CURRENT_VERSION=${RELEASE_VERSION}

# Pure-Go runtime for every non-API role: background workers, session managers,
# maintenance commands, and the initContainer that injects ccplant into agent
# Pods. Keeping this image separate prevents those roles from inheriting the
# CGO-backed libSQL server dependency graph.
FROM runtime-base AS ccplant

COPY --from=cli-builder /app/bin/ccplant /usr/local/bin/ccplant

ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/usr/local/bin/ccplant"]

# CGO-backed control-plane API runtime. Keep the CLI as a compatibility shim:
# existing session-manager installations may retain ccplant-api as their image
# repository while auto-upgrading, and use this image to inject the CLI into
# session Pods. New non-API deployments should use the ccplant target above.
FROM runtime-base AS api

COPY --from=cli-builder /app/bin/ccplant /usr/local/bin/ccplant
COPY --from=server-builder /app/bin/ccplant-server /usr/local/bin/ccplant-server
COPY --from=codex /codex /usr/local/bin/codex

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD curl --fail --silent --max-time 2 http://127.0.0.1:8080/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/ccplant-server"]

# Compatibility runtime for Docker Compose and local process sessions.
# Kubernetes managers use the ccplant target and inject its CLI into ccplant-agent.
FROM ghcr.io/ccplant/ccplant-agent:assets-41fa05ca721bb28d5adc05ee201f7d9f AS runtime
COPY --from=cli-builder /app/bin/ccplant /opt/ccplant/bin/ccplant
COPY --from=server-builder /app/bin/ccplant-server /opt/ccplant/bin/ccplant-server
