# agentapi-proxy

A session-based proxy server for [coder/agentapi](https://github.com/coder/agentapi) that provides process provisioning and lifecycle management for multiple agentapi server instances.

## Features

- **Session Management**: Create and manage multiple agentapi server instances with unique session IDs
- **Process Provisioning**: Dynamically spawn agentapi servers on available ports
- **Environment Configuration**: Pass custom environment variables to agentapi server instances
- **Script Support**: Execute custom startup scripts (with GitHub integration support)
- **Session Search**: Query and filter active sessions by user ID and status
- **Request Routing**: Proxy requests to appropriate agentapi server instances based on session ID
- **Authentication & Authorization**: Role-based access control with API key management
- **Session Persistence**: Session Manager-owned checkpoint persistence across suspend/resume
- **Graceful Shutdown**: Proper cleanup of all running sessions on server shutdown
- **Client Library**: Go client for programmatic interaction with the proxy server

### Conversation recovery on persistent volumes

On Kubernetes with the volume backend, Claude ACP and Codex ACP keep their workspace and adapter data on the session PVC. Once the agent is ready, the provisioner checks bridge history, forks, cursors and delivery markers every minute. It verifies the adapter mount and the active transcript before writing a changed snapshot. A failed write leaves the previous archive in place for the next attempt. This avoids copying live Codex SQLite files during autosave.

When the same session starts again with its PVC, the provisioner keeps live files and restores missing state. A saved thread must load successfully. An unreadable archive stops startup so it can be inspected. Before the first snapshot, a matching live thread ID and transcript can still allow recovery. The initial prompt is skipped during same-session recovery to avoid repeating external actions.

Codex can issue a thread ID before the first prompt creates a durable transcript. The bridge marks this state on the PVC and clears the marker before sending the first prompt. On pod replacement, the provisioner permits a fresh thread only for a matching unused ID with no transcript and at most startup metadata in the history. Older checkpoints without this marker still require a successful load.

The last minute of bridge events or more can be missing after an abrupt stop, especially if saves fail. Look for `Conversation autosave failed` in provisioner logs. Recovery requires an intact PVC and a valid runtime allocation. It does not restore running processes or replace lost credentials. Object storage checkpoints are unchanged.

## Architecture

The proxy acts as a reverse proxy and process manager:

1. **Session Creation**: `/start` endpoint creates new agentapi server instances
2. **Request Routing**: `/:sessionId/*` routes requests to the appropriate backend server
3. **Session Discovery**: `/search` endpoint lists and filters active sessions

Each session runs an independent agentapi server process on a unique port, allowing isolated workspaces for different users or projects.

## Installation

### From Source

```bash
# Clone the repository
git clone https://github.com/takutakahashi/agentapi-proxy.git
cd agentapi-proxy

# Install dependencies
make install-deps

# Build the binary
make build
```

### Using Docker

```bash
docker pull ghcr.io/takutakahashi/agentapi-proxy:latest
```

### API-only container

The lightweight image runs the API, workers and Kubernetes session managers.
It contains the statically linked `ccplant` binary, Codex for device authentication,
CA certificates and timezone data, and runs as UID/GID 999. Agent session tools
are provided by the separate `ccplant-agent` image.

```bash
# Build locally (linux/amd64 or linux/arm64)
docker build --target api -t ccplant-api:local backend

# Run with the default file-backed store
docker run --rm -p 8080:8080 \
  -e AGENTAPI_KV_STORE_BACKEND=libsql \
  -e AGENTAPI_KV_STORE_DATABASE_URL=file:///tmp/agentapi-api.db \
  ccplant-api:local

curl --fail http://localhost:8080/health
```

Production deployments should set `AGENTAPI_KV_STORE_BACKEND` and
`AGENTAPI_KV_STORE_DATABASE_URL` (plus `AGENTAPI_KV_STORE_AUTH_TOKEN` when the
database requires one). Set `AGENTAPI_SESSION_MANAGER_API_URL` and
`AGENTAPI_SESSION_MANAGER_API_TOKEN` when session execution is remote.
Authentication, Redis, encryption, and provider-specific environment variables remain
feature-dependent; the Helm chart renders these from `api.*` values. Mount a
JSON/YAML config and add `--config /path/to/config` to `ccplant-server` only when file-based
configuration is preferred. Static API/OpenAPI content is embedded in the Go
binary, so `backend/public` and source configuration examples are not copied.

Two role-specific multi-architecture images are published for each release:
`ghcr.io/ccplant/ccplant-api:<release-tag>` contains only the CGO-backed API server,
while `ghcr.io/ccplant/ccplant:<release-tag>` contains the pure-Go CLI used by
workers, Session Managers, and Kubernetes CLI injection. Kubernetes sessions run
the separately versioned `ccplant-agent:assets-<hash>` image. An initContainer
copies the CLI from the `ccplant` image into an `emptyDir`, mounted at
`/opt/ccplant/bin`. The full `ccplant-backend` image extends these assets for
direct/local process sessions.

Session image and CLI source overrides are available in Helm under
`kubernetesSession.image` / `cliImage` (or
`sessionManager.kubernetesSession.image` / `cliImage` for the dedicated manager).
Without Helm, use `AGENTAPI_K8S_SESSION_IMAGE` and
`AGENTAPI_K8S_SESSION_CLI_IMAGE`. See [Agent image lifecycle](../docs/guide/agent-image.md).

## Usage

### Starting the Server

```bash
# Using the built binary
./bin/ccplant-server

# With custom configuration
./bin/ccplant-server --config config.json --port 8080 --verbose

# Using Docker
docker run -p 8080:8080 -v $(pwd)/config.json:/app/config.json ghcr.io/takutakahashi/agentapi-proxy:latest --config /app/config.json
```

### Command Line Options

- `--port, -p`: Port to listen on (default: 8080)
- `--config, -c`: Configuration file path (default: config.json)
- `--verbose, -v`: Enable verbose logging

Remote libSQL maintenance commands use the same CGO-backed binary:

```bash
./bin/ccplant-server kv-store --help
```

They are intentionally absent from the pure-Go `ccplant` CLI.

### Collecting backend profiles

The API process serves Go pprof at `http://127.0.0.1:6060/debug/pprof/` in
its own network namespace. In Kubernetes, the Helm deployment also binds
the private Pod IP. From a client that can reach the Pod network, use
`http://<api-pod-ip>:6060/debug/pprof/`. The API Service and Ingress have no
pprof route. Operators with `pods/portforward` access can also select the API
Pod from outside the Pod network:

```bash
kubectl -n <namespace> port-forward --address 127.0.0.1 pod/<api-pod> 6060:6060
```

From another terminal, collect a heap profile:

```bash
go tool pprof http://127.0.0.1:6060/debug/pprof/heap
```

On Fly.io, authorized operators can run the request inside the API Machine:

```bash
fly ssh console --app <api-app> --quiet --command 'curl -fsS http://127.0.0.1:6060/debug/pprof/heap' > heap.pb.gz
go tool pprof heap.pb.gz
```

### Checking a Helm Installation

Use `doctor` to inspect the latest Helm release revision and verify every
Kubernetes Secret referenced by its user-supplied values. The command checks
that each Secret exists and that referenced keys contain non-empty data. It
never prints Secret values.

```bash
agentapi-proxy doctor \
	--namespace agentapi-ui
```

By default, both the `agentapi-proxy` and `agentapi-ui` releases are checked.
Use one or more `--release` flags to select specific releases:

```bash
agentapi-proxy doctor -n agentapi-ui \
  --release agentapi-proxy \
  --release agentapi-ui
```

The command uses the standard Kubernetes client configuration resolution
(in-cluster credentials or `KUBECONFIG`) and exits non-zero if a release or
startup Deployment is unavailable, or if a startup-required Secret, key, or
value is missing. Secrets for optional features such as GitHub, VAPID, SCIA,
Slack, and ingress TLS are reported as `WARN` when incomplete. Sensitive-looking
literal values and missing Service endpoints are also non-blocking warnings.

### Planning a Helm Chart Migration

Use the read-only migration preflight before moving split backend/frontend
releases to the `ccplant` chart:

```bash
agentapi-proxy helm migrate plan \
  --namespace agentapi-ui \
  --version 0.3.2 \
  --values-out ccplant-shadow-values.yaml
```

The command checks the stable `control` Service, shared session RBAC, referenced
Secrets, runtime resource ownership, PVCs, and legacy session callbacks. It
generates mode-`0600` shadow values and prints suggested Helm/kubectl commands,
but never changes the cluster or executes those commands. A blocking finding
causes a non-zero exit status. Use `--output json` or `--output yaml` for
automation.

After the shadow release is installed, verify it without changing routing:

```bash
agentapi-proxy helm migrate verify \
  --namespace agentapi-ui \
  --target-release ccplant
```

`verify` checks rollout readiness, Service endpoints, `/health` through the
Kubernetes API Service proxy, current `control` routing, runtime resources, and
the shared release-independent worker Leases. Run it once during shadowing and
again after switching `control`; the reported phase changes from `shadow` to
`cutover`.

### Configuration

Configuration is managed through environment variables and Kubernetes ConfigMaps. See the Helm chart values for detailed configuration options.

## API Endpoints

### External Session Manager allocation compatibility

The API does not serve `GET /internal/external-session-manager/allocations/next`.
Regenerating clients from `/public/openapi.json` removes
`getNextExternalSessionManagerAllocation`. Remove calls to that method and
upgrade legacy Managers that poll this path to a Runner-based release.
Runners poll `GET /internal/session-runners/allocations/next` with Runner
credentials. Provisioners poll `GET /internal/session-allocations/next` with
a Provisioner token. Do not forward Manager tokens to either endpoint.

### Session Management

#### Create Session

**POST** `/start`

Create a new agentapi server instance.

```bash
curl -X POST http://localhost:8080/start \
  -H "Content-Type: application/json" \
  -d '{
    "user_id": "alice",
    "environment": {
      "GITHUB_TOKEN": "your-token",
      "WORKSPACE_NAME": "my-project"
    }
  }'
```

**Response:**
```json
{
  "session_id": "550e8400-e29b-41d4-a716-446655440000"
}
```


#### Search Sessions

**GET** `/search`

List and filter active sessions.

```bash
# List all sessions
curl http://localhost:8080/search

# Filter by user ID
curl http://localhost:8080/search?user_id=alice

# Filter by status
curl http://localhost:8080/search?status=active
```

**Response:**
```json
{
  "sessions": [
    {
      "session_id": "550e8400-e29b-41d4-a716-446655440000",
      "user_id": "alice",
      "status": "active",
      "started_at": "2024-01-01T12:00:00Z",
      "port": 9000
    }
  ]
}
```

#### Route to Session

**ANY** `/:sessionId/*`

Route requests to the agentapi server instance for the given session.

```bash
# Forward request to session's agentapi server
curl http://localhost:8080/550e8400-e29b-41d4-a716-446655440000/api/workspaces
```

For detailed API documentation, see [docs/api.md](docs/api.md).

For External Session Manager setup, including allocator-mode registration and
External Session Manager configuration, see [docs/external-session-manager.md](docs/external-session-manager.md).

## Authentication

agentapi-proxy supports flexible authentication mechanisms:

- **Static API Keys**: Pre-configured API keys with role-based permissions
- **GitHub OAuth**: GitHub tokens remain supported by default. Set `AGENTAPI_AUTH_GITHUB_ALLOW_LEGACY_TOKENS=false` to use ccplant browser tokens and server-side Connections.
- **GitHub OAuth Flow**: Full OAuth2 flow for web applications
- **Hybrid Mode**: Combine multiple authentication methods

### Quick Start

#### Static API Keys
```json
{
  "auth": {
    "enabled": true,
    "static": {
      "enabled": true,
      "header_name": "X-API-Key",
      "api_keys": [
        {
          "key": "your-api-key",
          "user_id": "alice",
          "role": "admin",
          "permissions": ["*"]
        }
      ]
    }
  }
}
```

#### GitHub OAuth Setup
```json
{
  "auth": {
    "enabled": true,
    "github": {
      "enabled": true,
      "oauth": {
        "client_id": "${GITHUB_CLIENT_ID}",
        "client_secret": "${GITHUB_CLIENT_SECRET}",
        "scope": "read:user read:org project"
      }
    }
  }
}
```

For detailed setup instructions:
- [GitHub OAuth](docs/github-authentication.md)
- [GitHub OAuth Flow](docs/github-oauth.md)
- [GitHub OAuth Quick Start](docs/github-oauth-quickstart.md)
- [RBAC Configuration](docs/rbac.md)

### Try the OAuth Demo
Check out the [OAuth Demo Application](examples/oauth-demo/) to see GitHub OAuth in action.

### Fly API signing key

On Fly, an API using `libsql-encrypted` or `postgres-encrypted` persists its
provisioner signing key as `ccplant-api-signing-<FLY_APP_NAME>` in the configured
KV namespace. The dedicated `agentapi_encryption_keys` table receives existing
signing records from the fallback table on startup without re-encryption. The existing KV encryption provider, including Cloud KMS,
protects the record. All replicas must use the same namespace and keyring.
If the record is absent, the API imports the configured
`AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN` exactly as supplied, or generates a key
when no token is configured. Keep the same token on all replicas during rollout.
Once startup succeeds, the environment variable can be removed. If a supplied
token differs from the stored key, startup fails without overwriting the record.
Restore the matching configuration before retrying. Automatic persistence
requires encrypted replicas.

The `kv-store rotate-key` command rewraps data keys and preserves the signing
key. Changing the signing key itself invalidates existing session identities.

The first deployment cannot recover an earlier process's in-memory key.
Restart affected sessions once to issue fresh identities. Preserve this record
during migrations. A decryption failure stops startup to prevent accidental
rotation. Changing the Fly app name or deleting the record creates a new identity
on the next start.

## Client Library

Use the Go client library for programmatic access:

```go
package main

import (
    "context"
    "log"
    
    "github.com/takutakahashi/agentapi-proxy/pkg/client"
)

func main() {
    // Create client
    c := client.NewClient("http://localhost:8080")
    
    // Start new session
    resp, err := c.Start(context.Background(), &client.StartRequest{
        UserID: "alice",
        Environment: map[string]string{
            "GITHUB_TOKEN": "your-token",
        },
    })
    if err != nil {
        log.Fatal(err)
    }
    
    log.Printf("Created session: %s", resp.SessionID)
    
    // Search sessions
    sessions, err := c.Search(context.Background(), "alice", "active")
    if err != nil {
        log.Fatal(err)
    }
    
    log.Printf("Found %d sessions", len(sessions.Sessions))
}
```

## Development

### Prerequisites

- Go 1.23+
- [golangci-lint](https://golangci-lint.run/)
- [coder/agentapi](https://github.com/coder/agentapi) binary (for testing)

### Building and Testing

```bash
# Format code
make gofmt

# Run linting
make lint

# Run tests
make test

# Run full CI pipeline
make ci

# Build binary
make build

# Run end-to-end tests (requires agentapi binary)
make e2e
```

### Project Structure

```
├── cmd/
│   └── agentapi-proxy/     # Binary entry point
├── pkg/
│   ├── client/             # Go client library
│   ├── config/             # Configuration management
│   └── proxy/              # Core proxy server logic
│       └── scripts/        # Embedded startup scripts
├── docs/                   # Documentation
└── .github/workflows/      # CI/CD pipelines
```

## Scripts

The proxy supports custom startup scripts for agentapi servers:

- `agentapi_default.sh`: Default startup script
- `agentapi_with_github.sh`: Script with GitHub integration

Scripts are embedded in the binary and extracted to temporary files at runtime.

## Environment Variables

Sessions can receive custom environment variables:

- **CCPLANT_BINARY_PATH**: Path to the proxy executable used by containers,
  provisioners, ACP startup commands, and generated hooks. Defaults to
  `agentapi-proxy`.
- **GITHUB_TOKEN**: GitHub personal access token
- **WORKSPACE_NAME**: Custom workspace identifier  
- **DEBUG**: Enable debug mode for agentapi

## License

See LICENSE file for details.

### Audit logs

The API stores audit events as individual records in the application KV store.
Records include the HTTP method, matched route, response status, authenticated
actor when available, and source IP. The response header `X-Audit-Event-ID`
identifies the corresponding record. Set `AGENTAPI_AUDIT_TRUSTED_PROXY_CIDRS`
to a comma-separated list of the CIDRs of your HTTP proxies to resolve the
source through `X-Forwarded-For`. With no trusted proxy CIDRs, the direct peer
address is used. Set `AGENTAPI_API_AUDIT_DISABLED=1` to disable API request
audit writes while leaving executor audit ingestion and audit read APIs
available.

In Kubernetes sessions with the executor enabled, the executor sends the
arguments and working directory to the parent API via the provisioner's Unix
socket before starting Bash. The parent validates the session credential and
records the invocation under that session. The executor returns exit code 126
if the audit socket is unset or the parent does not acknowledge the event. API requests still complete if
their audit write fails, and the API logs the storage error with the event ID.
Bash invocations are recorded at submission, including those that later fail
to start. Command arguments can contain sensitive data. The API does not
collect request bodies, environment variables, or command stdin/stdout.

Administrators can read a request via `GET /admin/audit-events/{id}` or list a
session's invocations via `GET /admin/audit-events/executor/{sessionId}`. The
records are stored as KV Secret documents and are retained after session deletion.

The admin **Audit logs** page uses `GET /admin/audit-events` with an opaque
`next_cursor` supplied by the API. Each request reads up to 25 records by
default, with a maximum of 50. SQL backends page over an index of persisted
audit events. The Kubernetes backend uses the API server's continuation
token. The list omits Bash arguments and the UI fetches them only when an
administrator opens the event details.

Audit access is confined to the server namespace. Named personal admin
tokens need explicit `audit_event:list`, `audit_event:read`,
`audit_event:executor_list` or `audit_event:executor_read` for the
corresponding endpoint. Add `audit_event:sensitive` to disclose identities,
IP addresses, working directories and command arguments. The paginated
summary never returns command arguments.

GET and PUT `/admin/audit-events/retention` require `audit_event:retention_read`
and `audit_event:retention_update`, respectively. PUT accepts the current
string `version` and an integer `days` from 0 to 3650. Stale writes return
409. The default of zero retains records indefinitely. An hourly sweep
permanently deletes eligible records when a positive limit is configured.

### Opt-in ACP v2 runtime

Start a native v2 session with `ccplant acp-server --negotiate-protocol --socket /absolute/path.sock -- <adapter>`. The selected adapter must advertise the v2 session capability. Pi and ordinary launches use v1. If the adapter selects v1 during negotiation, the runtime starts a fresh v1 connection.

The runtime serves a single active conversation. `GET /session` returns its `sessionId`, current raw `state` (null when unconfirmed), latest lifecycle `baseline` result, initialize response and last committed `sequence`. `GET /messages` returns the current journal as JSON-RPC notifications. `GET /sse` streams the same notifications with increasing numeric SSE IDs. Reconnect with `Last-Event-ID` to receive only later entries. Each `session/baseline` starts a new foreground-state snapshot. A baseline with `reset: true` also replaces the current transcript. With `replay: true`, foreground state is synchronized after `replay_complete`.

`POST /rpc` accepts v2 JSON-RPC for the current conversation. In addition to prompt, cancel and close, it supports resume and capability-gated fork. The runtime's `session/load` alias requests `session/resume` with `replayFrom: { "type": "start" }`. A full load replaces the current transcript after the adapter completes replay. A successful fork switches the runtime to the returned session ID and starts its transcript from the fork baseline. Clients can explicitly load that session to retrieve its retained history.

Child announcements and subsequent child notifications use the same journal and SSE sequence as the root. The outer `sessionId` identifies which session each update belongs to. `GET /session` exposes current children by ID in `subagents`, with their immediate parent, foreground state and cancellation capability. Resume clears these live values. During replay, a session's `replay_complete` separates its history from current updates. A client can cancel a child while it advertises `capabilities.cancel`. The native runtime declines permission requests by returning `cancelled` for owned sessions.

The journal is stored beside `--history-file` with the suffix `.v2.json`, or beside `--session-file` (by default `{cwd}/.acp-session-id`) with that suffix. On restart, the runtime resumes the saved conversation and serves its durable history. An explicit full load refreshes adapter-retained history after an interruption. Starting with only a saved v1 session ID requests a full adapter replay. The opt-in runtime exposes native v2 payloads directly. Proxy and chat UI adoption are separate from this CLI path.
