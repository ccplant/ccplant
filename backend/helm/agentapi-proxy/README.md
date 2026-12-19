# AgentAPI Proxy Helm Chart

A Helm chart for deploying AgentAPI Proxy - a reverse proxy and process manager for agentapi server instances on Kubernetes.

## Process separation

The chart keeps three independent workloads in one chart: `ccplant-server` for
the API proxy, `ccplant worker` for background controllers, and `ccplant
session-manager` for allocation and Kubernetes session lifecycle. Each role has
its own image, ServiceAccount, credentials, persistence and Redis client values.
With libSQL persistence, API and worker do not mount Kubernetes credentials.
With Kubernetes KV persistence they receive a Secret/ConfigMap-only Role;
session workload RBAC remains exclusive to the session-manager.

The chart remains a single chart. Configure the independent workloads under
`api`, `worker` and `sessionManager`. Deprecated root proxy values are retained
only for upgrade compatibility.
Workers persist application records through the configured `kvStore` backend
and use Redis leases for leader election; they never create Kubernetes Lease
objects. Session creation, listing, messaging, deletion, and stock operations
are delegated to the backend control API. Enabling `worker` requires either
libSQL or Kubernetes KV persistence, bundled or external Redis, and a
worker-control Secret shared only with the API.

## GitHub token broker routing

To let sessions reach the GitHub token broker through the Kubernetes API Service,
enable:

```yaml
api:
  githubBroker:
    inCluster: true
```

The chart generates `AGENTAPI_GITHUB_BROKER_BASE_URL` as
`http://<API Service name>.<release namespace>.svc.cluster.local:<service.port>`.
This respects `fullnameOverride` and replaces any base URL supplied through
`env` or `api.env`. Enable it only when sessions can reach that cluster network.
The default is `false`, which leaves the existing URL selection unchanged.
The change applies to newly created broker sessions after the API rollout.

For the ccplant umbrella chart, use `backend.api.githubBroker.inCluster`.

## AWS KMS-backed libSQL encryption

Static AWS credentials and a single KMS key can be read from an existing
Kubernetes Secret without placing them in Helm values. For example, a Secret
named `aws-kms-secret` containing `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY`, `AGENTAPI_ENCRYPTION_KMS_REGION`, and
`AGENTAPI_ENCRYPTION_KMS_KEY_ID` can be used as follows:

```yaml
api:
  awsCredentials:
    accessKeyIdSecretRef:
      name: aws-kms-secret
      key: AWS_ACCESS_KEY_ID
    secretAccessKeySecretRef:
      name: aws-kms-secret
      key: AWS_SECRET_ACCESS_KEY

  kvStore:
    backend: ""
    primary:
      backend: libsql-encrypted
      databaseUrlSecretRef:
        name: agentapi-kv
      authTokenSecretRef:
        name: agentapi-kv
      encryption:
        provider: aws-kms-branch-scoped
        activeKeyId: primary
        kmsRegionSecretRef:
          name: aws-kms-secret
          key: AGENTAPI_ENCRYPTION_KMS_REGION
        kmsKeyIdSecretRef:
          name: aws-kms-secret
          key: AGENTAPI_ENCRYPTION_KMS_KEY_ID
```

Set `api.awsCredentials.sessionTokenSecretRef` as well when using temporary
AWS credentials. Prefer workload identity over static credentials when the
Kubernetes platform supports it. The KMS key needs `kms:Encrypt` and
`kms:Decrypt` permissions.

## Migrating application KV stores

The API is the single owner of SlackBot application data. Workers obtain
SlackBot configuration and credentials through the authenticated worker API;
their local Kubernetes clients are reserved for runtime coordination.

Configure the source as `api.kvStore.primary`, the destination as
`api.kvStore.secondary`, and use `api.kvStore.replication.mode=rollback`.
After every API replica is running the new configuration, invoke `ccplant
kv-store migrate` from a separate Kubernetes Job or operator shell. The chart
does not run data migration in an init container, so API rollout and restart do
not wait for the backfill. Reads remain on the primary and request mutations are
dual-written while the CLI copies existing records. See
`docs/libsql-resource-persistence.md` for CLI flags and verification steps.

After backfill and verification, switching the API primary also changes the
SlackBot store observed by workers. For a rollback window, the chart accepts a
libSQL or encrypted-libSQL primary with a Kubernetes secondary. Session-manager
application data still uses its separately configured KV backend.

## Cloud Run manifest

The same application values can render the API as a Google Cloud Run Knative
Service by setting `cloudRun.enabled=true` and selecting
`templates/cloud-run-service.yaml`. Settings under `api`, `config`, `github`
and `scia` are shared with the Kubernetes Deployment;
`cloudRun` contains platform-only service and scaling settings. For Cloud Run,
an optional `cloudRun.authConfigSecretRef` can mount an auth configuration file
from Google Cloud Secret Manager. The secret contents remain environment-owned
and are not stored in the chart:

```yaml
cloudRun:
  authConfigSecretRef:
    name: my-auth-config
    key: latest
```

When configured, the secret version is mounted at
`/etc/auth-config/auth-config.yaml` and `AGENTAPI_AUTH_CONFIG_FILE` points to
that path. The Cloud Run runtime service account must have Secret Manager
Secret Accessor permission for the referenced secret.

The `key` in a Secret Manager-backed `secretRef` is its version such as
`latest`. Secret values must not be stored in Helm values.

```yaml
worker:
  enabled: true
  controlApi:
    tokenSecretRef:
      name: worker-control
  slackApi:
    tokenSecretRef:
      name: slack-worker-control
  slack:
    enabled: true
    tokenSecretRef:
      name: slack-socket-mode
  kvStore:
    backend: libsql
    databaseUrlSecretRef:
      name: worker-libsql
  redis:
    addr: redis.example:6379
  schedule:
    enabled: true

api:
  kvStore:
    backend: libsql
    databaseUrlSecretRef:
      name: api-libsql
  redis:
    addr: redis.example:6379
  encryption:
    keySecretRef:
      name: application-encryption
  workerControl:
    tokenSecretRef:
      name: worker-control
    executionTokenSigningKeySecretRef:
      name: worker-execution-signing
  slackWorker:
    tokenSecretRef:
      name: slack-worker-control
  sessionManager:
    url: http://agentapi-proxy-session-manager:8080
    tokenSecretRef:
      name: manager-internal

sessionManager:
  enabled: true
  internalApi:
    tokenSecretRef:
      name: manager-internal
  encryption:
    keySecretRef:
      name: application-encryption
  kvStore:
    backend: libsql
    databaseUrlSecretRef:
      name: manager-libsql
  redis:
    addr: redis.example:6379
  kubernetesSession:
    provisioner:
      tokenSecretRef:
        name: agentapi-provisioner-token

  # Optional: register this manager with an external parent.
  externalRegistration:
    enabled: true
    upstreamUrl: https://control.example.com
    connectionTokenSecretRef:
      name: session-manager-credentials
    hmacSecretRef:
      name: session-manager-credentials
```

## Prerequisites

- Kubernetes 1.21+
- Helm 3.0+

## Installing the Chart

### From Local Chart

To install the chart with the release name `my-agentapi-proxy`:

```bash
helm install my-agentapi-proxy ./helm/agentapi-proxy
```

The default `values.yaml` is a minimal single-replica API-only installation.
Session allocation, SCIA, persistent session workspaces,
background workers, OpenTelemetry collection, and Redis are opt-in. More than
one API replica requires the bundled Redis or `api.redis.addr`.

### Migrating legacy values

Charts that ran the API, workers, and Kubernetes session lifecycle in one
process used root-level values. Convert those values before enabling the
separated workloads:

```bash
helm get values agentapi-proxy -n agentapi -o yaml > legacy-values.yaml

ccplant helm migrate-values \
  --input legacy-values.yaml \
  --output separated-values.yaml \
  --namespace agentapi \
  --release agentapi-proxy \
  --worker-control-secret agentapi-worker-control \
  --manager-internal-secret agentapi-session-manager-internal \
  --encryption-secret agentapi-application-encryption \
  --provisioner-secret agentapi-provisioner-token \
  --migrate-secrets

helm upgrade agentapi-proxy oci://ghcr.io/ccplant/charts/agentapi-proxy \
  -n agentapi -f separated-values.yaml
```

The converter preserves all legacy keys and adds the independent `api`,
`worker`, and `sessionManager` sections. With `--migrate-secrets`, it creates
the four referenced Secrets in `--namespace`, preserves existing target keys,
copies the legacy inline encryption key, and copies the legacy provisioner
Secret's `token` key to `provisioner-token`. Missing credentials are generated
with cryptographically secure randomness. Existing keys are never overwritten;
the command fails before writing Secrets when legacy and destination values
conflict. Without this option, the referenced
Secrets must exist before the upgrade. Existing separated
role sections are rejected unless `--force` is explicitly supplied. Verify
that the migrated root image contains the `worker` and `session-manager`
subcommands; older monolithic images cannot run the separated Deployments.
Legacy `env` and `envFrom` entries are copied to every role for compatibility;
remove API-only or worker-only entries after confirming the migration.
For legacy libSQL configurations without an explicit KV namespace, the
converter preserves `kubernetesSession.namespace` as the logical namespace so
existing schedules, profiles, and other resources remain visible.

### From OCI Registry (Recommended)

Once published to ghcr.io, you can install directly from the OCI registry:

```bash
helm install my-agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy --version 0.1.0
```

The command deploys AgentAPI Proxy on the Kubernetes cluster in the default configuration. The [Parameters](#parameters) section lists the parameters that can be configured during installation.

> **Note**: For OCI registry publishing instructions, see [OCI_REGISTRY.md](../OCI_REGISTRY.md)

## Uninstalling the Chart

To uninstall/delete the `my-agentapi-proxy` deployment:

```bash
helm delete my-agentapi-proxy
```

The command removes all the Kubernetes components associated with the chart and deletes the release.

## Parameters

### Global parameters

| Name                      | Description                               | Value |
| ------------------------- | ----------------------------------------- | ----- |
| `nameOverride`            | String to partially override names       | `""`  |
| `fullnameOverride`        | String to fully override names           | `""`  |

### Image parameters

| Name                | Description                       | Value                                      |
| ------------------- | --------------------------------- | ------------------------------------------ |
| `api.image.repository` | API image repository | `ghcr.io/ccplant/ccplant-api` |
| `worker.image.repository` | Worker image repository | `ghcr.io/ccplant/ccplant` |
| `sessionManager.image.repository` | Session-manager image repository | `ghcr.io/ccplant/ccplant` |
| `kubernetesSession.image` | Independent session asset image | `ghcr.io/ccplant/ccplant-agent:assets-<hash>` |
| `kubernetesSession.cliImage` | CLI source copied by an initContainer | `ghcr.io/ccplant/ccplant` release image |
| `sessionManager.kubernetesSession.image` | Dedicated manager asset image | `ghcr.io/ccplant/ccplant-agent:assets-<hash>` |

The API, worker, and session-manager image tags always use the chart's
`appVersion`. Helm values can select each image repository, but cannot override
these image tags.

The API uses the server-only image. Workers and Kubernetes session managers use
the pure-Go `ccplant` image.
Session Pods use a separately published `ccplant-agent` image containing agent
CLIs, adapters, tools and configuration. An initContainer copies ccplant from
the manager release image into an `emptyDir` mounted at `/opt/ccplant/bin`.
The agent image uses a fixed content-based tag and `IfNotPresent`, so application
releases update only the CLI source. Direct/local process sessions still use
`ccplant-backend`, which bundles the CLI with the same agent assets.

See [Agent image lifecycle](../../../docs/guide/agent-image.md) for publishing
and custom registry configuration.

Override these independently from CI/CD environment variables by passing them
to Helm, for example:

```bash
helm upgrade --install backend ./backend/helm/agentapi-proxy \
  --set-string api.image.repository="${BACKEND_API_IMAGE_REPOSITORY}" \
  --set-string kubernetesSession.image="${SESSION_IMAGE}"
```

When running `ccplant` without Helm, `AGENTAPI_K8S_SESSION_IMAGE` selects the
session Pod image directly, and `AGENTAPI_K8S_SESSION_CLI_IMAGE` selects its CLI
source (empty disables injection for legacy images). A container cannot change its own Kubernetes image
from an environment variable; use `api.image.repository` to select the backend
API Deployment image.

### Deployment parameters

| Name                    | Description                                      | Value |
| ----------------------- | ------------------------------------------------ | ----- |
| `replicaCount`          | Number of AgentAPI Proxy replicas to deploy     | `1`   |
| `podAnnotations`        | Annotations for AgentAPI Proxy pods             | `{}`  |
| `podLabels`             | Extra labels for AgentAPI Proxy pods            | `{}`  |
| `podSecurityContext`    | Set AgentAPI Proxy pod's Security Context       | `{}`  |
| `securityContext`       | Set AgentAPI Proxy container's Security Context | `{}`  |

### Service parameters

| Name                  | Description                               | Value       |
| --------------------- | ----------------------------------------- | ----------- |
| `service.type`        | AgentAPI Proxy service type              | `ClusterIP` |
| `service.port`        | AgentAPI Proxy service HTTP port         | `8080`      |

### Ingress parameters

| Name                       | Description                                        | Value                    |
| -------------------------- | -------------------------------------------------- | ------------------------ |
| `ingress.enabled`          | Enable ingress record generation                   | `false`                  |
| `ingress.className`        | IngressClass that will be used                     | `nginx`                  |
| `ingress.annotations`      | Additional annotations for the Ingress resource   | `{}`                     |
| `ingress.hosts`            | An array with hosts and paths                      | `[{"host": "agentapi.example.com", "paths": [{"path": "/", "pathType": "Prefix"}]}]` |
| `ingress.tls`              | TLS configuration for ingress                      | `[]`                     |

### scia parameters

| Name                                               | Description                                      | Value |
| -------------------------------------------------- | ------------------------------------------------ | ----- |
| `scia.enabled`                                     | Deploy scia OAuth broker and configure sessions | `false` |
| `scia.publicBaseUrl`                               | Browser-facing scia base URL                    | `""` |
| `scia.credential`                                  | Google credential ID injected into sessions; empty disables Google OAuth config | `""` |
| `scia.todoistCredential`                           | Todoist credential ID injected into sessions    | `default.todoist` |
| `scia.userNamespace`                               | Optional fixed scia user namespace; empty derives it from each agentapi user | `""` |
| `scia.dynamicUserSecretNamePrefix`                 | Prefix for scia dynamic user token Secrets      | `scia-oauth-` |
| `scia.oauth.google.scopes`                         | Google OAuth scope choices exposed to the frontend and rendered into scia integration metadata | Calendar/Tasks defaults |
| `scia.oauth.todoist.scopes`                        | Todoist OAuth scope choices exposed to the frontend and rendered into scia integration metadata | Todoist defaults |
| `scia.oauth.google.secret.create`                  | Create a Kubernetes Secret for Google OAuth     | `false` |
| `scia.oauth.google.secret.existingSecret`          | Existing Secret containing Google OAuth values  | `""` |
| `scia.oauth.google.secret.clientIdKey`             | Secret key for the Google OAuth client ID       | `client-id` |
| `scia.oauth.google.secret.clientSecretKey`         | Secret key for the Google OAuth client secret   | `client-secret` |
| `scia.oauth.todoist.enabled`                       | Enable Todoist OAuth in scia                    | `false` |
| `scia.oauth.todoist.omitRedirectUrl`               | Omit Todoist redirect_uri from OAuth requests   | `false` |
| `scia.oauth.todoist.secret.create`                 | Create a Kubernetes Secret for Todoist OAuth    | `true` |
| `scia.oauth.todoist.secret.existingSecret`         | Existing Secret containing Todoist OAuth values | `""` |

### Application Configuration

| Name                                    | Description                               | Value     |
| --------------------------------------- | ----------------------------------------- | --------- |
| `config.enableMultipleUsers`            | Enable multi-user mode                   | `false`   |
| `config.auth.enabled`                   | Enable authentication                    | `false`   |

### Environment variables

| Name      | Description                           | Value |
| --------- | ------------------------------------- | ----- |
| `env`     | Environment variables as array        | `[]`  |
| `envFrom` | Environment variables from ConfigMaps/Secrets | `[]`  |

### Resource limits

Each workload can be sized independently in this chart:

| Name                                | Description                                      |
| ----------------------------------- | ------------------------------------------------ |
| `api.resources`                     | Public API container requests and limits         |
| `worker.resources`                  | Background worker container requests and limits  |
| `sessionManager.resources`          | Bundled session-manager requests and limits      |
| `sessionManager.kubernetesSession.resources` | Session Pod requests and limits          |
| `scia.resources`                    | SCIA proxy container requests and limits         |
| `resources`                         | Legacy fallback used when `api.resources` is empty |

Every resource value uses the standard Kubernetes shape:

```yaml
api:
  resources:
    requests: {cpu: "250m", memory: "256Mi"}
    limits: {cpu: "1", memory: "1Gi"}
```

### Service Account parameters

| Name                           | Description                                                | Value  |
| ------------------------------ | ---------------------------------------------------------- | ------ |
| `serviceAccount.create`        | Specifies whether a service account should be created     | `true` |
| `serviceAccount.automount`     | Automatically mount a ServiceAccount's API credentials    | `true` |
| `serviceAccount.annotations`   | Annotations to add to the service account                 | `{}`   |
| `serviceAccount.name`          | The name of the service account to use                    | `""`   |

### Other parameters

| Name           | Description                  | Value |
| -------------- | ---------------------------- | ----- |
| `nodeSelector` | Node labels for pod assignment | `{}`  |
| `tolerations`  | Tolerations for pod assignment | `[]`  |
| `affinity`     | Affinity for pod assignment    | `{}`  |

## Configuration Examples

### Basic Installation

```bash
# From local chart
helm install agentapi-proxy ./helm/agentapi-proxy

# From OCI registry
helm install agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy --version 0.1.0
```

### With Custom Values

```bash
# From local chart
helm install agentapi-proxy ./helm/agentapi-proxy \
  --set replicaCount=2

# From OCI registry
helm install agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy \
  --version 0.1.0 \
  --set replicaCount=2
```

### With Ingress Enabled

```yaml
# values.yaml
ingress:
  enabled: true
  className: nginx
  hosts:
    - host: agentapi.yourdomain.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: agentapi-tls
      hosts:
        - agentapi.yourdomain.com
```

```bash
# From local chart
helm install agentapi-proxy ./helm/agentapi-proxy -f values.yaml

# From OCI registry
helm install agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy --version 0.1.0 -f values.yaml
```

### Restricting `/internal` by source IP

With the combined ccplant chart and `frontend.ingress.enabled=true`, the
frontend Ingress routes `/api/v1/internal/*` and `/api/proxy/internal/*` to the
nginx sidecar with standard ingress settings. Go authenticates the forwarded
credentials. If you manage the frontend Ingress or HTTPRoute separately,
point those two path prefixes to the backend release's `-internal-proxy`
Service on the backend Service port.

For ingress-nginx, enable a dedicated, more-specific Ingress for `/internal`
and the two frontend aliases to restrict their source CIDRs.
Only requests whose source address matches `allowedCIDRs` are forwarded. Keep
application-level tokens enabled: the allowlist is an additional network
boundary, not a replacement for authentication.

```yaml
ingress:
  enabled: true
  className: nginx
  hosts:
    - host: agentapi.example.com
      paths:
        - path: /
          pathType: Prefix

internalIngress:
  enabled: true
  allowedCIDRs:
    - 10.0.0.0/8
    - 203.0.113.10/32
  hosts:
    - host: api.example.com
      paths:
        - path: /internal
          pathType: Prefix
    - host: example.com
      paths:
        - path: /api/v1/internal
          pathType: Prefix
        - path: /api/proxy/internal
          pathType: Prefix
  tls:
    - secretName: agentapi-tls
      hosts:
        - api.example.com
        - example.com
```

When `hosts` is omitted, the chart exposes `/internal` on the API host
(`global.apiHostname`) and the two frontend proxy paths `/api/v1/internal` and
`/api/proxy/internal` on the frontend host (`global.hostname`). Use `hosts` only
when these defaults need to be overridden. The internal Ingress targets an nginx
sidecar in the API Pod. It strips the frontend API prefix from the two aliases
and streams the request to Go on loopback. Provisioner and manager credentials
are forwarded to Go for authentication.

Rendering fails when `internalIngress.enabled=true` and `allowedCIDRs` is
empty, preventing an accidentally unrestricted internal Ingress. Ensure the
load balancer and ingress-nginx preserve the actual client address; otherwise
the allowlist may see the load balancer address instead.

Gateway API `HTTPRoute` does not define a portable source-IP match. Apply the
Gateway implementation's authorization policy (for example Envoy Gateway
`SecurityPolicy`, Istio `AuthorizationPolicy`, or a Cilium network policy)
instead of creating an unrestricted `/internal` HTTPRoute.

### With scia Google OAuth

```yaml
# values.yaml
config:
  hostname: agentapi.yourdomain.com

scia:
  enabled: true
  publicBaseUrl: https://agentapi.yourdomain.com
  credential: your-user.google
  oauth:
    google:
      scopes:
        - id: calendar-read
          value: https://www.googleapis.com/auth/calendar.readonly
          name: Google Calendar read-only
          enabled: true
        - id: tasks-read
          value: https://www.googleapis.com/auth/tasks.readonly
          name: Google Tasks read-only
          enabled: true
      secret:
        create: false
        existingSecret: scia-google-oauth
        clientIdKey: client-id
        clientSecretKey: client-secret
```

The `scia-google-oauth` Secret must contain the Google OAuth client ID and client secret. `scia.oauth.google.scopes` is rendered into scia integration metadata, and frontends can request a selected subset by posting those scope IDs to `/integrations/{id}/authorization-url`. When `ingress.enabled=true`, the chart routes `/oauth` and `/_scia` to the scia OAuth broker on the same host.

### With scia Todoist OAuth

```yaml
scia:
  enabled: true
  publicBaseUrl: https://agentapi.yourdomain.com
  todoistCredential: default.todoist
  oauth:
    todoist:
      enabled: true
      scope: data:read_write
      redirectUrl: https://agentapi.yourdomain.com/api/oauth/todoist/callback
      omitRedirectUrl: false
      secret:
        create: false
        existingSecret: scia-todoist-oauth
        clientIdKey: client-id
        clientSecretKey: client-secret
```

The `scia-todoist-oauth` Secret must contain the Todoist OAuth client ID and client secret. Register the same `redirectUrl` in the Todoist app console. The session sidecar injects the Todoist token for `api.todoist.com/api/v1/*` requests by default.

### With Environment Variables

```yaml
# values.yaml
env:
  - name: CLAUDE_ARGS
    value: "--dangerously-skip-permissions"

envFrom:
  - secretRef:
      name: agentapi-secrets
  - configMapRef:
      name: agentapi-config
```

### With Role-based Environment Variables

AgentAPI Proxy supports loading different environment variables based on the authenticated user's role. This allows for fine-grained configuration per user type.

```yaml
# values.yaml
config:
  roleEnvFiles:
    enabled: true
    path: "/etc/role-env-files"
    loadDefault: true

# Simple mapping: filename -> secret configuration
roleEnvFiles:
  enabled: true
  files:
    "default.env":
      secretName: "agentapi-env-default"
      key: "default.env"
    "admin.env":
      secretName: "agentapi-env-admin"
      key: "admin.env"
    "developer.env":
      secretName: "agentapi-env-developer"
      key: "developer.env"
    "user.env":
      secretName: "agentapi-env-user"
      key: "user.env"
    # You can also map files with different names:
    "database.env":
      secretName: "db-config-secret"
      key: "production.env"
```

Create secrets for each role:

```bash
# Default environment variables (applied to all roles)
kubectl create secret generic agentapi-env-default \
  --from-literal=default.env="LOG_LEVEL=info
DB_HOST=postgresql.default.svc.cluster.local
DB_PORT=5432"

# Admin-specific environment variables
kubectl create secret generic agentapi-env-admin \
  --from-literal=admin.env="LOG_LEVEL=debug
ADMIN_ACCESS=true
SECRET_KEY=admin-secret-123"

# Developer-specific environment variables
kubectl create secret generic agentapi-env-developer \
  --from-literal=developer.env="LOG_LEVEL=debug
DEV_ACCESS=true
FEATURE_FLAGS=dev,staging"

# User-specific environment variables
kubectl create secret generic agentapi-env-user \
  --from-literal=user.env="USER_ACCESS=true
FEATURE_FLAGS=production
API_RATE_LIMIT=100"
```

#### Flexible File Mapping

The new configuration format allows you to map any filename to any secret and key:

```yaml
roleEnvFiles:
  enabled: true
  files:
    # Standard role files
    "default.env":
      secretName: "common-config"
      key: "default.env"
    "admin.env":
      secretName: "admin-secrets"
      key: "admin-config"
    
    # Custom files from different secrets
    "database.env":
      secretName: "db-config"
      key: "production.env"
    "api-keys.env":
      secretName: "third-party-secrets"
      key: "api-credentials"
    "monitoring.env":
      secretName: "observability-config"
      key: "metrics.env"
```

This creates files in `/etc/role-env-files/`:
- `default.env` (from `common-config` secret, key `default.env`)
- `admin.env` (from `admin-secrets` secret, key `admin-config`)
- `database.env` (from `db-config` secret, key `production.env`)
- `api-keys.env` (from `third-party-secrets` secret, key `api-credentials`)
- `monitoring.env` (from `observability-config` secret, key `metrics.env`)

See [values-role-env-example.yaml](values-role-env-example.yaml) for a complete example with all secrets.

### GitHub App Repository Restriction

GitHub App installation tokens can be restricted to the repository being cloned or synced:

```yaml
github:
  app:
    repositoryRestriction: true
```

The default is `false`. When enabled, token generation requires a repository full name and sends the repository name in the GitHub installation token request body.

### Create Required Secrets

```bash
# Create secret for GitHub authentication
kubectl create secret generic agentapi-secrets \
  --from-literal=GITHUB_TOKEN=your-github-token \
  --from-literal=API_KEYS=key1,key2,key3

# For S3 with access keys (not recommended for production)
kubectl create secret generic agentapi-s3-credentials \
  --from-literal=access-key=your-access-key \
  --from-literal=secret-key=your-secret-key
```

### Cloudflare R2 for session suspend/resume

Session checkpoints can be stored in Cloudflare R2 through its S3-compatible
API. Create an R2 API token with Object Read & Write access to the bucket, then
store its credentials in Kubernetes:

```bash
kubectl create secret generic agentapi-r2-credentials \
  --from-literal=access-key-id='<R2_ACCESS_KEY_ID>' \
  --from-literal=secret-access-key='<R2_SECRET_ACCESS_KEY>'
```

Configure the Session Manager's shared S3 service once, then enable checkpoint
persistence. A configured `sessionPersistence.s3` selects that complete
feature-specific service; otherwise `sessionManager.s3` is used:

```yaml
sessionManager:
  s3:
    bucket: agentapi-sessions
    region: auto
    endpoint: https://<CLOUDFLARE_ACCOUNT_ID>.r2.cloudflarestorage.com
    accessKeyIdSecretRef:
      name: agentapi-r2-credentials
      key: access-key-id
    secretAccessKeySecretRef:
      name: agentapi-r2-credentials
      key: secret-access-key
  sessionPersistence:
    enabled: true
    backend: s3
    suspendAfter: 1h
```

The endpoint enables path-style S3 requests, which are supported by R2. The
credentials are injected only into the API or session-manager process that
owns checkpoint persistence, not into agent session Pods.

The API follows the same pattern with one `api.s3` shared by explicitly enabled
`api.objectStorage`, `api.workspace`, and `api.sessionPersistence` features. A configured
feature-local `s3` block selects a complete dedicated service. On EKS, leave credential
Secret references empty and set `eks.amazonaws.com/role-arn` under the role's
`serviceAccount.annotations`. The chart mounts the projected ServiceAccount
token when an S3 feature is enabled, and the AWS SDK uses IRSA's default
credential chain.

## Health Checks

The API probes default to `/health`; session-manager probes use `/livez` and
`/readyz`. They can be customized in values.yaml.

```yaml
livenessProbe:
  httpGet:
    path: /health
    port: http
  initialDelaySeconds: 30
  periodSeconds: 10

readinessProbe:
  httpGet:
    path: /health
    port: http
  initialDelaySeconds: 10
  periodSeconds: 5
```

## Scaling

The chart uses a Deployment. Single-replica operation does not require Redis.
For multiple API replicas, enable the bundled Redis or configure
`api.redis.addr`:

```bash
# Scale to 3 replicas (local chart)
helm upgrade agentapi-proxy ./helm/agentapi-proxy \
  --set api.replicaCount=3 \
  --set redis.enabled=true

# Scale to 3 replicas (OCI registry)
helm upgrade agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy \
  --version 0.1.0 \
  --set api.replicaCount=3 \
  --set redis.enabled=true
```

Runtime prompts, cancellation, and session events automatically use outbound-only
session HTTPS long polling when Redis is configured:

```bash
helm upgrade agentapi-proxy ./helm/agentapi-proxy \
  --set redis.enabled=true \
  --set sessionManager.redis.addr=redis.example:6379
```

Session-control Redis concurrency is split between short commands and blocking
long polls. Configure their per-Pod hard connection limits independently:

```bash
helm upgrade agentapi-proxy ./helm/agentapi-proxy \
  --set api.redis.sessionControlPoolSize=50 \
  --set api.redis.sessionControlBlockingPoolSize=400
```

Only backend pods connect to Redis. Session pods receive the backend control-plane
URL and provisioner token, but no Redis address or credentials. See
[`docs/session-control-long-poll.md`](../../docs/session-control-long-poll.md) for
the transport and retention model.

ESM sessions automatically use the direct Session Pod-to-parent runtime transport
when Redis is configured. See
[`docs/direct-session-runtime.md`](../../docs/direct-session-runtime.md).

## Troubleshooting

### Check Deployment status
```bash
kubectl get deployment
kubectl describe deployment agentapi-proxy
```

### Check pod logs
```bash
kubectl logs agentapi-proxy-0
kubectl logs -f agentapi-proxy-0  # Follow logs
```

### Check persistent volumes
```bash
kubectl get pvc
kubectl describe pvc data-agentapi-proxy-0
```

### Port forward for local access
```bash
kubectl port-forward agentapi-proxy-0 8080:8080
```

## Security Considerations

1. **Secrets Management**: Use Kubernetes Secrets for sensitive data like GitHub tokens
2. **RBAC**: The chart creates a ServiceAccount - configure RBAC as needed
3. **Network Policies**: Consider implementing network policies for production
4. **Image Security**: Use specific image tags and scan for vulnerabilities

## Upgrading

To upgrade an existing release:

```bash
# Upgrade from local chart
helm upgrade agentapi-proxy ./helm/agentapi-proxy

# Upgrade from OCI registry
helm upgrade agentapi-proxy oci://ghcr.io/takutakahashi/charts/agentapi-proxy --version 0.1.0
```

## Stable control-plane Service

The chart creates `control` as a release-independent endpoint for session
provisioners. It selects the API only in deprecated direct-session mode and
selects the dedicated session-manager whenever that role is enabled. The
Service is retained when its creating release is
uninstalled, allowing a blue/green deployment to move its selector to the new
proxy without recreating existing session workloads.

Install the shadow release without trying to create the shared Service or
fixed-name session RBAC:

```yaml
controlPlaneService:
  create: false

kubernetesSession:
  serviceAccountName: agentapi-proxy-session
  rbac:
    create: false
```

An explicit `kubernetesSession.provisioner.proxyUrl` takes precedence over the
stable Service. Set `controlPlaneService.enabled=false` to retain the previous
release-local Service behavior for new sessions.

## Values File Example

### Basic Setup
```yaml
replicaCount: 2

image:
  tag: "1.23.0"

service:
  type: LoadBalancer

ingress:
  enabled: true
  className: nginx
  hosts:
    - host: agentapi.example.com
      paths:
        - path: /
          pathType: Prefix

env:
  - name: CLAUDE_ARGS
    value: "--dangerously-skip-permissions"

envFrom:
  - secretRef:
      name: agentapi-secrets

resources:
  requests:
    memory: 1Gi
    cpu: 1000m
  limits:
    memory: 4Gi
    cpu: 4000m
```
