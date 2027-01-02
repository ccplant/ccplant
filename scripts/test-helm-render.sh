#!/usr/bin/env bash
set -euo pipefail

HELM_BIN="${HELM:-helm}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --namespace default >"$TMP_DIR/backend-default.yaml"
"$HELM_BIN" template frontend "$REPO_ROOT/frontend/helm/agentapi-ui" >"$TMP_DIR/frontend-default.yaml"
"$HELM_BIN" template ccplant "$REPO_ROOT/chart/ccplant" >"$TMP_DIR/ccplant-default.yaml"

"$HELM_BIN" template backend-resources "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.resources.requests.cpu=111m \
  --set api.resources.requests.memory=222Mi \
  --set api.resources.limits.cpu=333m \
  --set api.resources.limits.memory=444Mi \
  >"$TMP_DIR/backend-resources.yaml"

"$HELM_BIN" template frontend-resources "$REPO_ROOT/frontend/helm/agentapi-ui" \
  --set resources.requests.cpu=555m \
  --set resources.requests.memory=666Mi \
  --set resources.limits.cpu=777m \
  --set resources.limits.memory=888Mi \
  >"$TMP_DIR/frontend-resources.yaml"

"$HELM_BIN" template session-manager-resources "$REPO_ROOT/chart/session-manager" \
  --set resources.requests.cpu=901m \
  --set resources.requests.memory=902Mi \
  --set resources.limits.cpu=903m \
  --set resources.limits.memory=904Mi \
  >"$TMP_DIR/session-manager-resources.yaml"

"$HELM_BIN" template agentapi-proxy "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/internal-ingress.yaml \
  --set internalIngress.enabled=true \
  --set internalIngress.allowedCIDRs[0]=10.0.0.0/8 \
  --set internalIngress.hosts[0].host=api.xx.com \
  --set internalIngress.hosts[0].paths[0].path=/internal \
  --set internalIngress.hosts[0].paths[0].pathType=Prefix \
  --set internalIngress.hosts[1].host=xx.com \
  --set internalIngress.hosts[1].paths[0].path=/api/v1/internal \
  --set internalIngress.hosts[1].paths[0].pathType=Prefix \
  --set internalIngress.hosts[1].paths[1].path=/api/proxy/internal \
  --set internalIngress.hosts[1].paths[1].pathType=Prefix \
  >"$TMP_DIR/backend-internal-ingress.yaml"

"$HELM_BIN" template agentapi-proxy "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/internal-ingress.yaml \
  --set global.apiHostname=api.xx.com \
  --set global.hostname=xx.com \
  --set internalIngress.enabled=true \
  --set internalIngress.allowedCIDRs[0]=10.0.0.0/8 \
  >"$TMP_DIR/backend-default-internal-ingress.yaml"

assert_contains() {
  local pattern="$1"
  local file="$2"
  if ! grep -Eq "$pattern" "$file"; then
    echo "expected pattern not found: $pattern ($file)" >&2
    exit 1
  fi
}

assert_not_contains() {
  local pattern="$1"
  local file="$2"
  if grep -Eq "$pattern" "$file"; then
    echo "unexpected pattern found: $pattern ($file)" >&2
    exit 1
  fi
}

# Each component chart exposes resource tuning directly.
assert_contains 'cpu: 111m' "$TMP_DIR/backend-resources.yaml"
assert_contains 'memory: 222Mi' "$TMP_DIR/backend-resources.yaml"
assert_contains 'cpu: 333m' "$TMP_DIR/backend-resources.yaml"
assert_contains 'memory: 444Mi' "$TMP_DIR/backend-resources.yaml"
assert_contains 'cpu: 555m' "$TMP_DIR/frontend-resources.yaml"
assert_contains 'memory: 666Mi' "$TMP_DIR/frontend-resources.yaml"
assert_contains 'cpu: 777m' "$TMP_DIR/frontend-resources.yaml"
assert_contains 'memory: 888Mi' "$TMP_DIR/frontend-resources.yaml"
assert_contains 'cpu: 901m' "$TMP_DIR/session-manager-resources.yaml"
assert_contains 'memory: 902Mi' "$TMP_DIR/session-manager-resources.yaml"
assert_contains 'cpu: 903m' "$TMP_DIR/session-manager-resources.yaml"
assert_contains 'memory: 904Mi' "$TMP_DIR/session-manager-resources.yaml"

# Standalone Session Managers pass arbitrary sidecars and volume sources to
# runner Pod templates without attaching them to the manager Deployment.
"$HELM_BIN" template session-manager-extras "$REPO_ROOT/chart/session-manager" \
  --set 'extraContainers[0].name=config-watcher' \
  --set 'extraContainers[0].image=busybox:1.37' \
  --set 'extraContainers[0].command[0]=sleep' \
  --set 'extraContainers[0].command[1]=3600' \
  --set 'extraContainers[0].volumeMounts[0].name=watcher-config' \
  --set 'extraContainers[0].volumeMounts[0].mountPath=/etc/watcher' \
  --set 'extraContainers[0].volumeMounts[0].readOnly=true' \
  --set 'extraVolumes[0].name=watcher-config' \
  --set 'extraVolumes[0].configMap.name=watcher-config' \
  --show-only templates/deployment.yaml \
  >"$TMP_DIR/session-manager-extras-deployment.yaml"
"$HELM_BIN" template session-manager-extras "$REPO_ROOT/chart/session-manager" \
  --set 'extraContainers[0].name=config-watcher' \
  --set 'extraContainers[0].image=busybox:1.37' \
  --set 'extraContainers[0].command[0]=sleep' \
  --set 'extraContainers[0].command[1]=3600' \
  --set 'extraContainers[0].volumeMounts[0].name=watcher-config' \
  --set 'extraContainers[0].volumeMounts[0].mountPath=/etc/watcher' \
  --set 'extraContainers[0].volumeMounts[0].readOnly=true' \
  --set 'extraVolumes[0].name=watcher-config' \
  --set 'extraVolumes[0].configMap.name=watcher-config' \
  --show-only templates/session-configmap.yaml \
  >"$TMP_DIR/session-manager-extras-configmap.yaml"
assert_not_contains 'name: config-watcher' "$TMP_DIR/session-manager-extras-deployment.yaml"
assert_not_contains 'name: watcher-config' "$TMP_DIR/session-manager-extras-deployment.yaml"
assert_contains 'AGENTAPI_K8S_SESSION_POD_TEMPLATE_FILE' "$TMP_DIR/session-manager-extras-deployment.yaml"
assert_contains 'name: config-watcher' "$TMP_DIR/session-manager-extras-configmap.yaml"
assert_contains 'image: busybox:1.37' "$TMP_DIR/session-manager-extras-configmap.yaml"
assert_contains 'mountPath: /etc/watcher' "$TMP_DIR/session-manager-extras-configmap.yaml"
assert_contains 'configMap:' "$TMP_DIR/session-manager-extras-configmap.yaml"
assert_contains 'name: watcher-config' "$TMP_DIR/session-manager-extras-configmap.yaml"

assert_no_session_env_except_mcp_backfill() {
  local file="$1"
  local unexpected
  unexpected="$(grep 'AGENTAPI_K8S_SESSION_' "$file" | grep -Ev 'MCP_SERVERS_BASE_(SECRET|FILE)' || true)"
  if [[ -n "$unexpected" ]]; then
    echo "unexpected in-process session environment found ($file):" >&2
    echo "$unexpected" >&2
    exit 1
  fi
}

assert_contains 'ingressClassName: nginx' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'host: "api.xx.com"' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'host: "xx.com"' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'path: /internal' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'path: /api/v1/internal' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'path: /api/proxy/internal' "$TMP_DIR/backend-internal-ingress.yaml"
assert_contains 'host: "api.xx.com"' "$TMP_DIR/backend-default-internal-ingress.yaml"
assert_contains 'host: "xx.com"' "$TMP_DIR/backend-default-internal-ingress.yaml"
assert_contains 'path: /internal' "$TMP_DIR/backend-default-internal-ingress.yaml"
assert_contains 'path: /api/v1/internal' "$TMP_DIR/backend-default-internal-ingress.yaml"
assert_contains 'path: /api/proxy/internal' "$TMP_DIR/backend-default-internal-ingress.yaml"

assert_env_value() {
  local name="$1"
  local value="$2"
  local file="$3"
  if ! grep -A1 "name: ${name}" "$file" | grep -Fq "value: \"${value}\""; then
    echo "expected ${name}=${value} ($file)" >&2
    exit 1
  fi
}

legacy_auth_env=AGENTAPI_AUTH_GITHUB_ALLOW_LEGACY_TOKENS
assert_env_value "$legacy_auth_env" true "$TMP_DIR/backend-default.yaml"
assert_env_value "$legacy_auth_env" true "$TMP_DIR/ccplant-default.yaml"
"$HELM_BIN" template ccplant "$REPO_ROOT/chart/ccplant" \
  --set backend.config.auth.github.allowLegacyTokens=false \
  --set "backend.api.env[0].name=$legacy_auth_env" --set-string 'backend.api.env[0].value=true' \
  >"$TMP_DIR/legacy-login.yaml"
assert_env_value "$legacy_auth_env" false "$TMP_DIR/legacy-login.yaml"
test "$(grep -c "$legacy_auth_env" "$TMP_DIR/legacy-login.yaml")" -eq 1

# The API reads the legacy organization-wide MCP Secret through an optional
# volume so libSQL-only deployments do not need a Kubernetes API token.
assert_env_value 'AGENTAPI_K8S_SESSION_MCP_SERVERS_BASE_SECRET' 'mcp-servers-base' "$TMP_DIR/backend-default.yaml"
assert_env_value 'AGENTAPI_K8S_SESSION_MCP_SERVERS_BASE_FILE' '/etc/legacy-mcp-base/mcp-servers.json' "$TMP_DIR/backend-default.yaml"
assert_contains 'name: legacy-mcp-base' "$TMP_DIR/backend-default.yaml"
assert_contains 'secretName: "mcp-servers-base"' "$TMP_DIR/backend-default.yaml"

# Executor isolation defaults to enabled. Verify the explicit opt-out too.
"$HELM_BIN" template executor-builtin "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set kubernetesSession.enabled=true >"$TMP_DIR/executor-builtin-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED true "$TMP_DIR/executor-builtin-default.yaml"
"$HELM_BIN" template executor-builtin "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set kubernetesSession.enabled=true \
  --set kubernetesSession.executor.enabled=false >"$TMP_DIR/executor-builtin-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED false "$TMP_DIR/executor-builtin-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_MOLI_LAYOUT true "$TMP_DIR/executor-builtin-default.yaml"

"$HELM_BIN" template executor-manager "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  --set sessionManager.enabled=true \
  --set api.sessionManager.url=http://session-manager:8080 \
  --set api.sessionManager.tokenSecretRef.name=internal-api \
  --set sessionManager.internalApi.tokenSecretRef.name=internal-api \
  --set sessionManager.kubernetesSession.provisioner.tokenSecretRef.name=provisioner \
  --set sessionManager.kvStore.databaseUrl=file:///tmp/session-manager.db \
  >"$TMP_DIR/executor-manager-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED true "$TMP_DIR/executor-manager-default.yaml"
"$HELM_BIN" template executor-manager "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  --set sessionManager.enabled=true \
  --set api.sessionManager.url=http://session-manager:8080 \
  --set api.sessionManager.tokenSecretRef.name=internal-api \
  --set sessionManager.internalApi.tokenSecretRef.name=internal-api \
  --set sessionManager.kubernetesSession.provisioner.tokenSecretRef.name=provisioner \
  --set sessionManager.kvStore.databaseUrl=file:///tmp/session-manager.db \
  --set sessionManager.kubernetesSession.executor.enabled=false \
  >"$TMP_DIR/executor-manager-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED false "$TMP_DIR/executor-manager-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_MOLI_LAYOUT true "$TMP_DIR/executor-manager-default.yaml"

"$HELM_BIN" template executor-standalone "$REPO_ROOT/chart/session-manager" \
  >"$TMP_DIR/executor-standalone-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED true "$TMP_DIR/executor-standalone-default.yaml"
"$HELM_BIN" template executor-standalone "$REPO_ROOT/chart/session-manager" \
  --set session.executor.enabled=false >"$TMP_DIR/executor-standalone-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_EXECUTOR_ENABLED false "$TMP_DIR/executor-standalone-disabled.yaml"
assert_env_value AGENTAPI_K8S_SESSION_MOLI_LAYOUT true "$TMP_DIR/executor-standalone-default.yaml"

# Standalone DinD resources are opt-in. The bundled charts set defaults.
"$HELM_BIN" template dink "$REPO_ROOT/chart/session-manager" --set session.dind.mode=dink --set session.dind.slots=3 >"$TMP_DIR/dink.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE dink "$TMP_DIR/dink.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DINK_SLOTS 3 "$TMP_DIR/dink.yaml"
grep -q '^kind: ValidatingAdmissionPolicyBinding' "$TMP_DIR/dink.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE privileged "$TMP_DIR/executor-builtin-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE privileged "$TMP_DIR/executor-manager-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE privileged "$TMP_DIR/executor-standalone-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_CPU_REQUEST 2 "$TMP_DIR/executor-builtin-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MEMORY_LIMIT 2Gi "$TMP_DIR/executor-manager-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_CPU_REQUEST "" "$TMP_DIR/executor-standalone-default.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MEMORY_REQUEST "" "$TMP_DIR/executor-standalone-default.yaml"
"$HELM_BIN" template dind-standalone "$REPO_ROOT/chart/session-manager" \
  --set session.dind.mode=pod-userns \
  --set session.dind.resources.requests.cpu=250m \
  --set session.dind.resources.requests.memory=512Mi \
  --set session.dind.resources.limits.cpu=3 \
  --set session.dind.resources.limits.memory=4Gi \
  >"$TMP_DIR/dind-standalone.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_CPU_REQUEST 250m "$TMP_DIR/dind-standalone.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE pod-userns "$TMP_DIR/dind-standalone.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MEMORY_REQUEST 512Mi "$TMP_DIR/dind-standalone.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_CPU_LIMIT 3 "$TMP_DIR/dind-standalone.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MEMORY_LIMIT 4Gi "$TMP_DIR/dind-standalone.yaml"

"$HELM_BIN" template dind-builtin "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set kubernetesSession.enabled=true \
  --set kubernetesSession.dind.mode=pod-userns \
  >"$TMP_DIR/dind-builtin.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE pod-userns "$TMP_DIR/dind-builtin.yaml"

"$HELM_BIN" template dind-manager "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  --set sessionManager.enabled=true \
  --set api.sessionManager.url=http://session-manager:8080 \
  --set api.sessionManager.tokenSecretRef.name=internal-api \
  --set sessionManager.internalApi.tokenSecretRef.name=internal-api \
  --set sessionManager.kubernetesSession.provisioner.tokenSecretRef.name=provisioner \
  --set sessionManager.kvStore.databaseUrl=file:///tmp/session-manager.db \
  --set sessionManager.kubernetesSession.dind.mode=pod-userns \
  >"$TMP_DIR/dind-manager.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE pod-userns "$TMP_DIR/dind-manager.yaml"

# Existing releases that stored the old boolean continue to render the new,
# accurately named mode during an upgrade.
"$HELM_BIN" template dind-legacy-rootless "$REPO_ROOT/chart/session-manager" \
  --set session.dind.rootless=true \
  >"$TMP_DIR/dind-legacy-rootless.yaml"
assert_env_value AGENTAPI_K8S_SESSION_DIND_MODE pod-userns "$TMP_DIR/dind-legacy-rootless.yaml"

if "$HELM_BIN" template dind-invalid "$REPO_ROOT/chart/session-manager" \
  --set session.dind.mode=rootless >"$TMP_DIR/dind-invalid.yaml" 2>&1; then
  echo "expected unsupported session.dind.mode to fail rendering" >&2
  exit 1
fi

# Public-only session egress must retain the authenticated callback from pool
# runners to their own manager while denying arbitrary cluster-internal peers.
"$HELM_BIN" template isolated-manager "$REPO_ROOT/chart/session-manager" \
  --namespace isolated-sessions \
  --set session.isolation.egressMode=public-only \
  >"$TMP_DIR/isolated-manager.yaml"
assert_contains 'k8s:io.kubernetes.pod.namespace: "isolated-sessions"' "$TMP_DIR/isolated-manager.yaml"
assert_contains 'k8s:app.kubernetes.io/component: session-manager' "$TMP_DIR/isolated-manager.yaml"
assert_contains 'k8s:app.kubernetes.io/instance: "isolated-manager"' "$TMP_DIR/isolated-manager.yaml"
assert_contains 'port: "8080"' "$TMP_DIR/isolated-manager.yaml"

# Broker sessions can bypass the public ingress using the API Service. The
# opt-in value must track the actual Service name, namespace and port, and
# must not leave a duplicate override in the API environment.
assert_not_contains 'AGENTAPI_GITHUB_BROKER_BASE_URL' "$TMP_DIR/backend-default.yaml"
assert_not_contains 'AGENTAPI_GITHUB_BROKER_BASE_URL' "$TMP_DIR/ccplant-default.yaml"
"$HELM_BIN" template broker "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --namespace broker-test --show-only templates/deployment.yaml \
  --set api.githubBroker.inCluster=true >"$TMP_DIR/broker-in-cluster.yaml"
assert_contains 'value: "http://broker-agentapi-proxy.broker-test.svc.cluster.local:8080"' "$TMP_DIR/broker-in-cluster.yaml"
"$HELM_BIN" template broker "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --namespace broker-test --show-only templates/deployment.yaml \
  --set api.githubBroker.inCluster=true --set fullnameOverride=broker-api --set service.port=9090 \
  --set 'env[0].name=AGENTAPI_GITHUB_BROKER_BASE_URL' --set 'env[0].value=https://legacy.example' \
  --set 'api.env[0].name=AGENTAPI_GITHUB_BROKER_BASE_URL' --set 'api.env[0].value=https://custom.example' \
  >"$TMP_DIR/broker-in-cluster-overrides.yaml"
assert_contains 'value: "http://broker-api.broker-test.svc.cluster.local:9090"' "$TMP_DIR/broker-in-cluster-overrides.yaml"
assert_not_contains 'https://(legacy|custom).example' "$TMP_DIR/broker-in-cluster-overrides.yaml"
if [[ $(grep -c 'name: AGENTAPI_GITHUB_BROKER_BASE_URL' "$TMP_DIR/broker-in-cluster-overrides.yaml") -ne 1 ]]; then
  echo "expected exactly one broker base URL environment entry" >&2
  exit 1
fi

# Remote Codex auth workers can use a dedicated callback origin instead of a
# browser-derived URL that may sit behind an interactive authentication proxy.
assert_not_contains 'AGENTAPI_CODEX_DEVICE_AUTH_CALLBACK_BASE_URL' "$TMP_DIR/backend-default.yaml"
"$HELM_BIN" template codex-auth-callback "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set api.codexDeviceAuth.callbackBaseUrl=https://api.example.test \
  >"$TMP_DIR/codex-auth-callback.yaml"
assert_contains 'name: AGENTAPI_CODEX_DEVICE_AUTH_CALLBACK_BASE_URL' "$TMP_DIR/codex-auth-callback.yaml"
assert_contains 'value: "https://api.example.test"' "$TMP_DIR/codex-auth-callback.yaml"
assert_not_contains 'AGENTAPI_SCHEDULE_SESSION_TTL' "$TMP_DIR/backend-default.yaml"
assert_not_contains 'AGENTAPI_WEBHOOK_SESSION_TTL' "$TMP_DIR/backend-default.yaml"
assert_not_contains 'AGENTAPI_INTERACTIVE_SESSION_TTL' "$TMP_DIR/backend-default.yaml"
"$HELM_BIN" template session-ttl-defaults "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set api.scheduleSessions.ttl=24h --set api.webhookSessions.ttl=48h --set api.interactiveSessions.ttl=168h \
  >"$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'name: AGENTAPI_SCHEDULE_SESSION_TTL' "$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'value: "24h"' "$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'name: AGENTAPI_WEBHOOK_SESSION_TTL' "$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'value: "48h"' "$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'name: AGENTAPI_INTERACTIVE_SESSION_TTL' "$TMP_DIR/session-ttl-defaults.yaml"
assert_contains 'value: "168h"' "$TMP_DIR/session-ttl-defaults.yaml"
"$HELM_BIN" template ccplant "$REPO_ROOT/chart/ccplant" \
  --namespace broker-test --set backend.api.githubBroker.inCluster=true \
  --set backend.fullnameOverride=broker-api --set backend.service.port=9090 \
  >"$TMP_DIR/ccplant-broker-in-cluster.yaml"
assert_contains 'value: "http://broker-api.broker-test.svc.cluster.local:9090"' "$TMP_DIR/ccplant-broker-in-cluster.yaml"

"$HELM_BIN" template backend-kv-encryption "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.kvStore.primary.encryption.activeKeyId=current \
  --set api.kvStore.primary.encryption.keysSecretRef.name=agentapi-kv-keys >"$TMP_DIR/backend-kv-encryption.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID' "$TMP_DIR/backend-kv-encryption.yaml"
assert_contains 'value: "current"' "$TMP_DIR/backend-kv-encryption.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS' "$TMP_DIR/backend-kv-encryption.yaml"
assert_contains 'name: "agentapi-kv-keys"' "$TMP_DIR/backend-kv-encryption.yaml"

# KV migration is an explicit online CLI operation and must never gate API Pod
# startup through an init container.
assert_not_contains 'name: kv-store-migrate' "$TMP_DIR/backend-default.yaml"

# Keep Kubernetes as a rollback replica after contracting to libSQL. Only the
# API receives the Kubernetes token and KV Role because it owns application KV.
"$HELM_BIN" template backend-kv-rollback "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.kvStore.backend= \
  --set api.kvStore.primary.backend=libsql \
  --set api.kvStore.primary.databaseUrl=file:///tmp/primary.db \
  --set api.kvStore.secondary.backend=kubernetes \
  >"$TMP_DIR/backend-kv-rollback.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_PRIMARY_BACKEND' "$TMP_DIR/backend-kv-rollback.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_SECONDARY_BACKEND' "$TMP_DIR/backend-kv-rollback.yaml"
assert_contains 'value: "kubernetes"' "$TMP_DIR/backend-kv-rollback.yaml"
assert_contains 'name: backend-kv-rollback-agentapi-proxy-kvstore' "$TMP_DIR/backend-kv-rollback.yaml"

# A default install is API-only. It must not receive workload RBAC or any
# worker/session-manager configuration.
assert_contains '^  replicas: 1$' "$TMP_DIR/backend-default.yaml"
assert_contains '^  name: "?control"?$' "$TMP_DIR/backend-default.yaml"
assert_contains 'helm.sh/resource-policy: keep' "$TMP_DIR/backend-default.yaml"
assert_contains 'serviceAccountName: backend-agentapi-proxy' "$TMP_DIR/backend-default.yaml"
assert_contains 'automountServiceAccountToken: false' "$TMP_DIR/backend-default.yaml"
assert_contains 'image: "ghcr.io/ccplant/ccplant-api:1.173.0"' "$TMP_DIR/backend-default.yaml"
assert_contains 'command: \["/usr/local/bin/ccplant-server"\]' "$TMP_DIR/backend-default.yaml"
assert_contains '^[[:space:]]+- --metrics-port$' "$TMP_DIR/backend-default.yaml"
assert_contains '^[[:space:]]+name: metrics$' "$TMP_DIR/backend-default.yaml"
assert_contains 'prometheus.io/scrape: "true"' "$TMP_DIR/backend-default.yaml"
assert_contains 'prometheus.io/port: "9090"' "$TMP_DIR/backend-default.yaml"
assert_contains 'prometheus.io/path: /metrics' "$TMP_DIR/backend-default.yaml"
assert_not_contains '^kind: Role$' "$TMP_DIR/backend-default.yaml"
assert_not_contains '^kind: RoleBinding$' "$TMP_DIR/backend-default.yaml"
assert_no_session_env_except_mcp_backfill "$TMP_DIR/backend-default.yaml"
assert_not_contains 'AGENTAPI_WORKER_CONTROL_' "$TMP_DIR/backend-default.yaml"
assert_not_contains 'AGENTAPI_SESSION_MANAGER_' "$TMP_DIR/backend-default.yaml"

assert_contains 'name: AGENTAPI_SESSION_COUNT_ENABLED' "$TMP_DIR/backend-default.yaml"
"$HELM_BIN" template session-count "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  --set config.sessionCount.enabled=true \
  --set config.sessionCount.databaseUrlSecretRef.name=session-count-db \
  --set config.sessionCount.authTokenSecretRef.name=session-count-db \
  >"$TMP_DIR/session-count.yaml"
assert_contains 'name: AGENTAPI_SESSION_COUNT_BACKEND' "$TMP_DIR/session-count.yaml"
assert_contains 'name: AGENTAPI_SESSION_COUNT_DATABASE_URL' "$TMP_DIR/session-count.yaml"
assert_contains 'name: "session-count-db"' "$TMP_DIR/session-count.yaml"

"$HELM_BIN" template session-count-cloud-run "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/cloud-run-service.yaml \
  --set cloudRun.enabled=true \
  --set config.auth.github.allowLegacyTokens=false \
  --set cloudRun.service.name=session-count \
  --set cloudRun.service.project=test-project \
  --set cloudRun.service.region=asia-northeast1 \
  --set cloudRun.service.serviceAccount=test@example.com \
  --set cloudRun.imageDigest=sha256:test \
  --set config.sessionCount.enabled=true \
  --set config.sessionCount.databaseUrlSecretRef.name=session-count-db \
  --set config.sessionCount.authTokenSecretRef.name=session-count-db \
  >"$TMP_DIR/session-count-cloud-run.yaml"
assert_env_value "$legacy_auth_env" false "$TMP_DIR/session-count-cloud-run.yaml"
assert_contains 'name: AGENTAPI_SESSION_COUNT_ENABLED' "$TMP_DIR/session-count-cloud-run.yaml"
assert_contains 'name: AGENTAPI_SESSION_COUNT_DATABASE_URL' "$TMP_DIR/session-count-cloud-run.yaml"

# The umbrella chart selects the API image only for the API Deployment and the
# pure-Go ccplant image for all non-API roles.
assert_contains 'image: "ghcr.io/ccplant/ccplant-api:1.173.0"' "$TMP_DIR/ccplant-default.yaml"

# The API validates both schedule and TTL lease keys against this namespace.
for deployment in deployment worker-deployment; do
  "$HELM_BIN" template ccplant "$REPO_ROOT/backend/helm/agentapi-proxy" \
    -f "$REPO_ROOT/dev/k3s/values.yaml" --namespace ccplant-dev \
    --show-only "templates/$deployment.yaml" >"$TMP_DIR/$deployment.yaml"
  assert_contains 'name: AGENTAPI_SCHEDULE_WORKER_NAMESPACE, value: "ccplant-dev"' "$TMP_DIR/$deployment.yaml"
done

"$HELM_BIN" template backend-worker-default "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/worker-deployment.yaml \
  --set worker.enabled=true \
  --set api.workerControl.tokenSecretRef.name=worker-control \
  --set api.workerControl.executionTokenSigningKeySecretRef.name=worker-execution-signing \
  --set api.redis.addr=redis:6379 \
  --set worker.controlApi.tokenSecretRef.name=worker-control \
  --set worker.controlApi.executionTokenSigningKeySecretRef.name=worker-execution-signing \
  --set worker.kvStore.databaseUrl=file:///tmp/worker.db \
  >"$TMP_DIR/backend-worker-default.yaml"
assert_contains 'image: "ghcr.io/ccplant/ccplant:1.173.0"' "$TMP_DIR/backend-worker-default.yaml"
assert_contains 'automountServiceAccountToken: false' "$TMP_DIR/backend-worker-default.yaml"
assert_not_contains 'name: AGENTAPI_KV_STORE_BACKEND' "$TMP_DIR/backend-worker-default.yaml"
assert_not_contains 'name: AGENTAPI_KV_STORE_DATABASE_URL' "$TMP_DIR/backend-worker-default.yaml"

"$HELM_BIN" template backend-worker-slack "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/worker-deployment.yaml \
  --set worker.enabled=true \
  --set api.workerControl.tokenSecretRef.name=worker-control \
  --set api.workerControl.executionTokenSigningKeySecretRef.name=worker-execution-signing \
  --set api.slackWorker.tokenSecretRef.name=slack-worker-control \
  --set worker.controlApi.tokenSecretRef.name=worker-control \
  --set worker.controlApi.executionTokenSigningKeySecretRef.name=worker-execution-signing \
  --set worker.slack.enabled=true \
  --set worker.slackApi.tokenSecretRef.name=slack-worker-control \
  --set worker.slack.tokenSecretRef.name=slack-socket-mode \
  >"$TMP_DIR/backend-worker-slack.yaml"
assert_contains 'app.kubernetes.io/component: worker' "$TMP_DIR/backend-worker-slack.yaml"
assert_not_contains 'app.kubernetes.io/component: slack-worker' "$TMP_DIR/backend-worker-slack.yaml"
assert_contains 'name: AGENTAPI_SLACK_WORKER_TOKEN' "$TMP_DIR/backend-worker-slack.yaml"
assert_contains 'name: AGENTAPI_SLACK_APP_TOKEN' "$TMP_DIR/backend-worker-slack.yaml"
assert_contains 'name: AGENTAPI_SLACK_BOT_TOKEN' "$TMP_DIR/backend-worker-slack.yaml"

# Role image tags are release-controlled by Chart.appVersion and are not valid
# Helm values.
if "$HELM_BIN" template backend-image-tag-override "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.image.tag=untrusted >"$TMP_DIR/backend-image-tag-override.yaml" 2>"$TMP_DIR/backend-image-tag-override.err"; then
  echo "api.image.tag unexpectedly accepted" >&2
  exit 1
fi
assert_contains '[Aa]dditional propert(y|ies).*tag.*not allowed' "$TMP_DIR/backend-image-tag-override.err"

# Optional controllers and persistent components are disabled in the minimal defaults.
assert_not_contains 'name: AGENTAPI_SCHEDULE_WORKER_ENABLED' "$TMP_DIR/backend-default.yaml"
assert_not_contains 'app.kubernetes.io/component: worker' "$TMP_DIR/backend-default.yaml"
assert_not_contains '^kind: PersistentVolumeClaim$' "$TMP_DIR/ccplant-default.yaml"
assert_not_contains 'app.kubernetes.io/component: scia' "$TMP_DIR/ccplant-default.yaml"

# The frontend must configure the environment name consumed by the application
# and derive http URLs when TLS is disabled.
assert_contains 'name: ALLOWED_ORIGINS' "$TMP_DIR/frontend-default.yaml"
assert_contains 'value: "http://agentapi-ui.local"' "$TMP_DIR/frontend-default.yaml"
assert_not_contains 'name: NEXT_PUBLIC_ALLOWED_ORIGINS' "$TMP_DIR/frontend-default.yaml"
assert_contains 'key: cookie-encryption-secret' "$TMP_DIR/frontend-default.yaml"

# Sensitive runtime values can be supplied without being stored in Helm values.
"$HELM_BIN" template backend-secrets "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set config.auth.github.oauth.clientSecretRef.name=backend-runtime \
  --set config.auth.github.oauth.clientSecretRef.key=oauth-client-secret \
  --set github.tokenRef.name=backend-runtime \
  --set config.vapid.privateKeyRef.name=backend-runtime >"$TMP_DIR/backend-secrets.yaml"
assert_contains 'name: "backend-runtime"' "$TMP_DIR/backend-secrets.yaml"
assert_contains 'key: "oauth-client-secret"' "$TMP_DIR/backend-secrets.yaml"

# OpenTelemetry metadata comes from values while endpoint and auth headers are
# loaded from an existing Secret. Pod and release identity are added automatically.
"$HELM_BIN" template backend-otel "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set observability.openTelemetry.enabled=true \
  --set observability.openTelemetry.deploymentEnvironment=development \
  --set observability.openTelemetry.secretRef.name=grafana-cloud-otlp >"$TMP_DIR/backend-otel.yaml"
assert_contains 'name: OTEL_EXPORTER_OTLP_ENDPOINT' "$TMP_DIR/backend-otel.yaml"
assert_contains 'name: "grafana-cloud-otlp"' "$TMP_DIR/backend-otel.yaml"
assert_contains 'key: "OTEL_EXPORTER_OTLP_HEADERS"' "$TMP_DIR/backend-otel.yaml"
assert_contains 'fieldPath: metadata.name' "$TMP_DIR/backend-otel.yaml"
assert_contains 'deployment.environment=development,service.namespace=ccplant,service.version=1.173.0,service.instance.id=\$\(POD_NAME\)' "$TMP_DIR/backend-otel.yaml"

# Upgrades from chart versions that predate observability values may reuse a
# values object without that key. Rendering must remain backward compatible.
"$HELM_BIN" template backend-legacy "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set-json 'observability=null' >"$TMP_DIR/backend-legacy.yaml"
assert_not_contains 'name: OTEL_EXPORTER_OTLP_ENDPOINT' "$TMP_DIR/backend-legacy.yaml"

"$HELM_BIN" template frontend-secrets "$REPO_ROOT/frontend/helm/agentapi-ui" \
  --set envFrom[0].secretRef.name=frontend-runtime >"$TMP_DIR/frontend-secrets.yaml"
assert_contains 'name: frontend-runtime' "$TMP_DIR/frontend-secrets.yaml"

# Render all three process roles from independent values. Each role gets a
# unique image, command, ServiceAccount, credential audience, and env allowlist.
all_role_args=(
  --namespace separation-test
  --set api.image.repository=example/api
  --set api.kvStore.databaseUrlSecretRef.name=api-libsql
  --set api.redis.addr=redis-api.example:6380
  --set api.redis.db=4
  --set api.redis.tlsEnabled=true
  --set api.encryption.keySecretRef.name=shared-encryption
  --set api.workerControl.tokenSecretRef.name=worker-control
  --set api.workerControl.executionTokenSigningKeySecretRef.name=worker-execution-signing
  --set api.sessionManager.url=http://backend-session-manager.separation-test.svc.cluster.local:8080
  --set api.sessionManager.tokenSecretRef.name=manager-internal
  --set worker.enabled=true
  --set worker.image.repository=example/worker
  --set worker.controlApi.tokenSecretRef.name=worker-control
  --set worker.controlApi.executionTokenSigningKeySecretRef.name=worker-execution-signing
  --set worker.kvStore.databaseUrlSecretRef.name=worker-libsql
  --set config.notification.baseUrl=https://notifications.example
  --set sessionManager.enabled=true
  --set sessionManager.image.repository=example/session-manager
  --set sessionManager.internalApi.tokenSecretRef.name=manager-internal
  --set sessionManager.encryption.keySecretRef.name=shared-encryption
  --set sessionManager.kvStore.databaseUrlSecretRef.name=manager-libsql
  --set sessionManager.redis.addr=redis.example:6380
  --set sessionManager.sessionPersistence.backend=s3
  --set sessionManager.sessionPersistence.s3.bucket=manager-sessions
  --set sessionManager.sessionPersistence.s3.region=auto
  --set sessionManager.sessionPersistence.s3.endpoint=https://account-id.r2.cloudflarestorage.com
  --set sessionManager.sessionPersistence.s3.accessKeyIdSecretRef.name=r2-credentials
  --set sessionManager.sessionPersistence.s3.secretAccessKeySecretRef.name=r2-credentials
  --set sessionManager.scia.enabled=true
  --set scia.enabled=true
  --set sessionManager.scia.publicBaseUrl=https://api.example
  --set sessionManager.github.tokenRef.name=manager-github
  --set sessionManager.kubernetesSession.provisioner.tokenSecretRef.name=provisioner
)
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  "${all_role_args[@]}" >"$TMP_DIR/backend-all-roles.yaml"
for template in deployment worker-deployment session-manager-deployment; do
  "$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
    --show-only "templates/${template}.yaml" "${all_role_args[@]}" \
    >"$TMP_DIR/backend-${template}.yaml"
done
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/rolebinding.yaml "${all_role_args[@]}" \
  >"$TMP_DIR/backend-manager-rolebinding.yaml"
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.versionUrl=https://app.example/api/v1/health \
  >"$TMP_DIR/backend-manager-version-poller.yaml"
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.kubernetesSession.basePort=0 \
  >"$TMP_DIR/backend-manager-default-port.yaml"

# A parent-registered Kubernetes session manager is stateless and may run with
# multiple replicas without a remote Redis. Kubernetes Lease elects its single
# upstream allocation/control worker.
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.replicaCount=2 \
  --set-string sessionManager.redis.addr= \
  --set sessionManager.externalRegistration.enabled=true \
  --set sessionManager.externalRegistration.upstreamUrl=https://parent.example \
  --set sessionManager.externalRegistration.connectionTokenSecretRef.name=manager-connection \
  --set sessionManager.externalRegistration.hmacSecretRef.name=manager-hmac \
  >"$TMP_DIR/backend-remote-manager-no-redis.yaml"

assert_contains 'image: "example/api:1.173.0"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'serviceAccountName: backend-agentapi-proxy' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'automountServiceAccountToken: false' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'command: \["/usr/local/bin/ccplant-server"\]' "$TMP_DIR/backend-deployment.yaml"
assert_contains '^[[:space:]]+- --metrics-port$' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_WORKER_CONTROL_TOKEN' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_API_URL' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_API_TOKEN' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'replicas: 2' "$TMP_DIR/backend-remote-manager-no-redis.yaml"
assert_not_contains 'name: AGENTAPI_REDIS_ADDR' "$TMP_DIR/backend-remote-manager-no-redis.yaml"
assert_contains 'resources: \["leases"\]' "$TMP_DIR/backend-all-roles.yaml"
assert_contains 'value: "true"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: "worker-control"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: "manager-internal"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_DATABASE_URL' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: "api-libsql"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_REDIS_DB, value: "4"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: AGENTAPI_REDIS_TLS_ENABLED, value: "true"' "$TMP_DIR/backend-deployment.yaml"
assert_contains 'name: "shared-encryption"' "$TMP_DIR/backend-deployment.yaml"
assert_not_contains 'AGENTAPI_SESSION_PERSISTENCE_' "$TMP_DIR/backend-deployment.yaml"
# The isolated manager handles provisioning. The API signs broker requests
# using the configured token and advertises its own Service to agents.
assert_env_value AGENTAPI_K8S_SESSION_PROVISIONER_PROXY_URL http://backend-agentapi-proxy.separation-test.svc.cluster.local:8080 "$TMP_DIR/backend-deployment.yaml"
grep -A1 'name: AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN$' "$TMP_DIR/backend-deployment.yaml" | grep -Fq 'secretKeyRef: {name: "provisioner", key: "provisioner-token"}'
assert_no_session_env_except_mcp_backfill <(grep -Ev 'name: AGENTAPI_K8S_SESSION_PROVISIONER_(TOKEN|PROXY_URL)$' "$TMP_DIR/backend-deployment.yaml")
assert_contains 'name: AGENTAPI_SCHEDULE_WORKER_NAMESPACE, value: "separation-test"' "$TMP_DIR/backend-deployment.yaml"
assert_not_contains 'AGENTAPI_SCHEDULE_WORKER_' <(grep -v "name: AGENTAPI_SCHEDULE_WORKER_NAMESPACE," "$TMP_DIR/backend-deployment.yaml")
assert_not_contains 'AGENTAPI_SESSION_MANAGER_INTERNAL_API_TOKEN' "$TMP_DIR/backend-deployment.yaml"
test "$(grep -c 'name: "provisioner"' "$TMP_DIR/backend-deployment.yaml")" -eq 1

assert_contains 'image: "example/worker:1.173.0"' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'serviceAccountName: backend-agentapi-proxy-worker' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'automountServiceAccountToken: false' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'args: \["worker"\]' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: AGENTAPI_WORKER_CONTROL_API_URL' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: AGENTAPI_WORKER_CONTROL_TOKEN' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: NOTIFICATION_BASE_URL' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'value: "https://notifications.example"' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: "worker-control"' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_NAMESPACE' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'name: AGENTAPI_KV_STORE_DATABASE_URL' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'name: AGENTAPI_REDIS_' "$TMP_DIR/backend-worker-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_TTL_WORKER_LEASE_DURATION' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'AGENTAPI_SESSION_TTL_WORKER_ENABLED' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'AGENTAPI_STOCK_INVENTORY_WORKER_' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'AGENTAPI_SESSION_MANAGER_' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'name: "manager-internal"' "$TMP_DIR/backend-worker-deployment.yaml"
assert_not_contains 'name: "provisioner"' "$TMP_DIR/backend-worker-deployment.yaml"

assert_contains 'image: "example/session-manager:1.173.0"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_AUTO_UPGRADE, value: "true"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'AGENTAPI_SESSION_MANAGER_UPGRADE_VERSION_URL' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_UPGRADE_VERSION_URL, value: "https://app.example/api/v1/health"' "$TMP_DIR/backend-manager-version-poller.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_DEPLOYMENT_NAME' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_IMAGE_REPOSITORY' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'name: AGENTAPI_SESSION_MANAGER_CURRENT_VERSION' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_IMAGE' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_BASE_PORT, value: "9000"' "$TMP_DIR/backend-manager-default-port.yaml"
assert_contains 'serviceAccountName: backend-agentapi-proxy-session-manager' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'automountServiceAccountToken: true' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains '^[[:space:]]+- session-manager$' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains '^[[:space:]]+- --port$' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains '^[[:space:]]+- "8080"$' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_INTERNAL_API_TOKEN' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_LOCAL_URL, value: "http://control.separation-test.svc.cluster.local:8080"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_DURATION' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME, value: "backend-agentapi-proxy-session-manager"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_ENCRYPTION_KEY' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: "shared-encryption"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_BUCKET, value: "manager-sessions"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_ACCESS_KEY_ID' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_SECRET_ACCESS_KEY' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: "r2-credentials"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_SCIA_ENABLED, value: "true"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_GITHUB_SECRET_NAME' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'livenessProbe:' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'readinessProbe:' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'path: /livez' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'path: /readyz' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'AGENTAPI_SESSION_MANAGER_UPSTREAM_URL' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'AGENTAPI_WORKER_CONTROL_' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'AGENTAPI_SCHEDULE_WORKER_' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'name: "worker-control"' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_BACKEND' "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_DATABASE_URL' "$TMP_DIR/backend-session-manager-deployment.yaml"

# Kubernetes-only application persistence is owned by the API. Worker and
# session-manager values are ignored for application KV access.
"$HELM_BIN" template backend-kubernetes-kv "$REPO_ROOT/backend/helm/agentapi-proxy" \
  "${all_role_args[@]}" \
  --set api.kvStore.backend=kubernetes \
  --set api.kvStore.databaseUrlSecretRef.name= \
  --set worker.kvStore.backend=kubernetes \
  --set worker.kvStore.databaseUrlSecretRef.name= \
  --set sessionManager.kvStore.backend=kubernetes \
  --set sessionManager.kvStore.databaseUrlSecretRef.name= \
  >"$TMP_DIR/backend-kubernetes-kv.yaml"
assert_contains 'name: AGENTAPI_KV_STORE_BACKEND' "$TMP_DIR/backend-kubernetes-kv.yaml"
assert_contains 'value: "kubernetes"' "$TMP_DIR/backend-kubernetes-kv.yaml"
assert_contains 'name: backend-kubernetes-kv-agentapi-proxy-kvstore' "$TMP_DIR/backend-kubernetes-kv.yaml"
assert_contains 'automountServiceAccountToken: true' "$TMP_DIR/backend-kubernetes-kv.yaml"
assert_not_contains 'name: AGENTAPI_KV_STORE_DATABASE_URL' "$TMP_DIR/backend-kubernetes-kv.yaml"
assert_not_contains 'name: AGENTAPI_KV_STORE_AUTH_TOKEN' "$TMP_DIR/backend-kubernetes-kv.yaml"

assert_contains '^  name: backend-agentapi-proxy-session-manager$' "$TMP_DIR/backend-manager-rolebinding.yaml"
assert_contains '^    name: backend-agentapi-proxy-session-manager$' "$TMP_DIR/backend-manager-rolebinding.yaml"
assert_not_contains '^    name: backend-agentapi-proxy$' "$TMP_DIR/backend-manager-rolebinding.yaml"
assert_not_contains '^    name: backend-agentapi-proxy-worker$' "$TMP_DIR/backend-manager-rolebinding.yaml"

assert_contains 'name: backend-agentapi-proxy-worker' "$TMP_DIR/backend-all-roles.yaml"
assert_contains 'name: backend-agentapi-proxy-session-manager' "$TMP_DIR/backend-all-roles.yaml"
assert_contains 'app.kubernetes.io/component: session-manager' "$TMP_DIR/backend-all-roles.yaml"
assert_contains 'name: backend-agentapi-proxy-session-manager' "$TMP_DIR/backend-all-roles.yaml"
assert_contains 'verbs: \["get", "list", "create", "update", "patch", "delete"\]' "$TMP_DIR/backend-all-roles.yaml"

# A shadow API release can reuse the stable control-plane Service without
# creating it. Role-local values remain nil-safe for legacy --reuse-values.
jq -e '.properties.leaderElection.required | index("migrateLegacyLease") | not' \
  chart/session-manager/values.schema.json >/dev/null

"$HELM_BIN" template ccplant-shadow "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --namespace default \
  --set controlPlaneService.create=false >"$TMP_DIR/backend-shadow.yaml"
assert_not_contains '^  name: "?control"?$' "$TMP_DIR/backend-shadow.yaml"
assert_not_contains '^  name: agentapi-proxy-session$' "$TMP_DIR/backend-shadow.yaml"

"$HELM_BIN" template backend-legacy "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --skip-schema-validation \
  --set-json 'api=null' \
  --set-json 'worker=null' \
  --set-json 'sessionManager=null' >"$TMP_DIR/backend-legacy-roles.yaml"
assert_contains 'command: \["/usr/local/bin/ccplant-server"\]' "$TMP_DIR/backend-legacy-roles.yaml"
assert_contains '^[[:space:]]+- --metrics-port$' "$TMP_DIR/backend-legacy-roles.yaml"
assert_not_contains 'app.kubernetes.io/component: worker' "$TMP_DIR/backend-legacy-roles.yaml"
assert_not_contains 'app.kubernetes.io/component: session-manager' "$TMP_DIR/backend-legacy-roles.yaml"

# Enabling a role without its independent credentials/storage is rejected at
# schema validation rather than failing later in a Pod.
if "$HELM_BIN" template invalid-worker "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set worker.enabled=true >"$TMP_DIR/backend-invalid-worker.yaml" 2>/dev/null; then
  echo "worker.enabled=true without role credentials unexpectedly passed" >&2
  exit 1
fi
if "$HELM_BIN" template invalid-manager "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set sessionManager.enabled=true >"$TMP_DIR/backend-invalid-manager.yaml" 2>/dev/null; then
  echo "sessionManager.enabled=true without role credentials unexpectedly passed" >&2
  exit 1
fi

# External registration is an optional manager mode. Local managers do not
# need parent credentials, while enabling registration requires its three
# independent inputs.
if "$HELM_BIN" template invalid-manager-registration "$REPO_ROOT/backend/helm/agentapi-proxy" \
  "${all_role_args[@]}" \
  --set sessionManager.externalRegistration.enabled=true \
  >"$TMP_DIR/backend-invalid-manager-registration.yaml" 2>/dev/null; then
  echo "external manager registration without credentials unexpectedly passed" >&2
  exit 1
fi
"$HELM_BIN" template manager-registration "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.externalRegistration.enabled=true \
  --set sessionManager.externalRegistration.upstreamUrl=https://upstream.example \
  --set sessionManager.externalRegistration.connectionTokenSecretRef.name=manager-connection \
  --set sessionManager.externalRegistration.hmacSecretRef.name=manager-hmac \
  >"$TMP_DIR/backend-manager-registration.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_UPSTREAM_URL' "$TMP_DIR/backend-manager-registration.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_CONNECTION_TOKEN' "$TMP_DIR/backend-manager-registration.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_HMAC_SECRET' "$TMP_DIR/backend-manager-registration.yaml"

# The built-in manager can opt in to the same runner/ESM registry while keeping
# its private API role. One values block feeds both the API and manager Pods.
if "$HELM_BIN" template invalid-builtin "$REPO_ROOT/backend/helm/agentapi-proxy" \
  "${all_role_args[@]}" \
  --set sessionManager.builtin.enabled=true \
  --set sessionManager.builtin.managerId=builtin-separation \
  --set sessionManager.builtin.connectionTokenSecretRef.name=builtin-connection \
  >"$TMP_DIR/backend-invalid-builtin.yaml" 2>/dev/null; then
  echo "built-in registration without a pool unexpectedly passed" >&2
  exit 1
fi
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.builtin.enabled=true \
  --set sessionManager.builtin.managerId=builtin-separation \
  --set sessionManager.builtin.name='Built-in Kubernetes manager' \
  --set sessionManager.builtin.pool.name=builtin \
  --set sessionManager.builtin.connectionTokenSecretRef.name=builtin-connection \
  >"$TMP_DIR/backend-builtin-api.yaml"
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --show-only templates/session-manager-deployment.yaml \
  "${all_role_args[@]}" \
  --set sessionManager.builtin.enabled=true \
  --set sessionManager.builtin.managerId=builtin-separation \
  --set sessionManager.builtin.name='Built-in Kubernetes manager' \
  --set sessionManager.builtin.pool.name=builtin \
  --set sessionManager.builtin.connectionTokenSecretRef.name=builtin-connection \
  >"$TMP_DIR/backend-builtin-manager.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_BUILTIN_MANAGER_ID, value: "builtin-separation"' "$TMP_DIR/backend-builtin-api.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_BUILTIN_POOL, value: "builtin"' "$TMP_DIR/backend-builtin-api.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_BUILTIN_POOL_WEIGHT, value: "1"' "$TMP_DIR/backend-builtin-api.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ID, value: "builtin-separation"' "$TMP_DIR/backend-builtin-manager.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_RUNNER_POOL, value: "builtin"' "$TMP_DIR/backend-builtin-manager.yaml"
assert_contains 'name: "builtin-connection"' "$TMP_DIR/backend-builtin-api.yaml"
assert_contains 'name: "builtin-connection"' "$TMP_DIR/backend-builtin-manager.yaml"

# TLS-enabled frontend URLs must use https.
"$HELM_BIN" template frontend "$REPO_ROOT/frontend/helm/agentapi-ui" \
  --set ingress.enabled=true \
  --set ingress.tls[0].secretName=frontend-tls \
  --set ingress.tls[0].hosts[0]=agentapi.example.com \
  --set hostname=agentapi.example.com >"$TMP_DIR/frontend-tls.yaml"
assert_contains 'value: "https://agentapi.example.com"' "$TMP_DIR/frontend-tls.yaml"

# Redis is required even for a single API replica.
if "$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set redis.enabled=false >"$TMP_DIR/backend-no-redis.yaml" 2>/dev/null; then
  echo "API without Redis unexpectedly passed schema validation" >&2
  exit 1
fi
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.replicaCount=2 >"$TMP_DIR/backend-replicas.yaml"

echo "Helm render assertions passed"

# Application versions affect only the CLI source, never the cached assets.
agent_image="ghcr.io/ccplant/ccplant-agent:$("$REPO_ROOT/scripts/agent-image-tag.sh")"
"$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set image.tag=v9.9.9 >"$TMP_DIR/manager-agent-assets.yaml"
assert_contains "value: \"${agent_image}\"" "$TMP_DIR/manager-agent-assets.yaml"
assert_not_contains 'name: AGENTAPI_K8S_SESSION_CLI_IMAGE' "$TMP_DIR/manager-agent-assets.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_IMAGE_REPOSITORY, value: "ghcr.io/ccplant/ccplant"' "$TMP_DIR/manager-agent-assets.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_SERVICE_ACCOUNT, value: "agentapi-proxy-session"' "$TMP_DIR/manager-agent-assets.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_DISABLE_SERVICE_ACCOUNT_TOKEN, value: "true"' "$TMP_DIR/manager-agent-assets.yaml"
assert_not_contains 'name: AGENTAPI_SESSION_MANAGER_CURRENT_VERSION' "$TMP_DIR/manager-agent-assets.yaml"
"$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set session.cliImage=registry.example/legacy-cli >"$TMP_DIR/manager-legacy-cli-value.yaml"
assert_not_contains 'registry.example/legacy-cli' "$TMP_DIR/manager-legacy-cli-value.yaml"
assert_not_contains 'name: AGENTAPI_K8S_SESSION_CLI_IMAGE' "$TMP_DIR/manager-legacy-cli-value.yaml"

"$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set session.nodeSelector.workload=agent-session \
  --set session.tolerations[0].key=dedicated \
  --set session.tolerations[0].operator=Equal \
  --set session.tolerations[0].value=agent-session \
  --set session.tolerations[0].effect=NoSchedule \
  --set session.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].key=workload \
  --set session.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].operator=In \
  --set session.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].values[0]=agent-session \
  --set-string session.podResources.requests.cpu=250m \
  >"$TMP_DIR/manager-session-scheduling.yaml"
assert_contains 'name: AGENTAPI_K8S_SESSION_CONFIG_FILE' "$TMP_DIR/manager-session-scheduling.yaml"
assert_not_contains 'name: AGENTAPI_K8S_SESSION_POD_TEMPLATE_FILE' "$TMP_DIR/manager-session-scheduling.yaml"
assert_contains 'workload: agent-session' "$TMP_DIR/manager-session-scheduling.yaml"
assert_contains 'effect: NoSchedule' "$TMP_DIR/manager-session-scheduling.yaml"
assert_contains 'pod_resources:' "$TMP_DIR/manager-session-scheduling.yaml"
assert_contains 'cpu: 250m' "$TMP_DIR/manager-session-scheduling.yaml"
if "$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set session.podTemplate.spec.priorityClassName=legacy >"$TMP_DIR/removed-pod-template.log" 2>&1; then
  echo "expected session.podTemplate to be rejected" >&2
  exit 1
fi
assert_contains 'session.podTemplate was removed' "$TMP_DIR/removed-pod-template.log"
assert_contains 'mountPath: /etc/k8s-session-config' "$TMP_DIR/manager-session-scheduling.yaml"
"$HELM_BIN" template backend "$REPO_ROOT/backend/helm/agentapi-proxy" \
  "${all_role_args[@]}" \
  --set sessionManager.kubernetesSession.cliImage=registry.example/legacy-cli \
  >"$TMP_DIR/backend-manager-legacy-cli-value.yaml"
assert_not_contains 'registry.example/legacy-cli' "$TMP_DIR/backend-manager-legacy-cli-value.yaml"
assert_not_contains 'name: AGENTAPI_K8S_SESSION_CLI_IMAGE' "$TMP_DIR/backend-manager-legacy-cli-value.yaml"

# Independent standalone managers in one namespace must not share names or the
# Kubernetes Lease that elects the allocation worker.
"$HELM_BIN" template manager-a "$REPO_ROOT/chart/session-manager" \
  --namespace shared-managers >"$TMP_DIR/manager-a.yaml"
"$HELM_BIN" template manager-b "$REPO_ROOT/chart/session-manager" \
  --namespace shared-managers >"$TMP_DIR/manager-b.yaml"
assert_contains '^  name: manager-a-session-manager$' "$TMP_DIR/manager-a.yaml"
assert_contains '^  name: manager-b-session-manager$' "$TMP_DIR/manager-b.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME, value: "manager-a-session-manager"' "$TMP_DIR/manager-a.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_LOCAL_URL, value: "http://manager-a-session-manager.shared-managers.svc.cluster.local:8080"' "$TMP_DIR/manager-a.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME, value: "manager-b-session-manager"' "$TMP_DIR/manager-b.yaml"
assert_not_contains '^  name: manager-b-session-manager$' "$TMP_DIR/manager-a.yaml"
"$HELM_BIN" template legacy-manager "$REPO_ROOT/chart/session-manager" \
  --namespace shared-managers --set fullnameOverride=session-manager \
  >"$TMP_DIR/manager-legacy-name.yaml"
assert_contains '^  name: session-manager$' "$TMP_DIR/manager-legacy-name.yaml"
assert_contains 'name: AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME, value: "session-manager"' "$TMP_DIR/manager-legacy-name.yaml"
assert_not_contains '^  name: legacy-manager-session-manager$' "$TMP_DIR/manager-legacy-name.yaml"
"$HELM_BIN" template migrating-manager "$REPO_ROOT/chart/session-manager" \
  --set leaderElection.migrateLegacyLease=true >"$TMP_DIR/manager-lease-migration.yaml"
assert_contains '^  strategy:$' "$TMP_DIR/manager-lease-migration.yaml"
assert_contains '^    type: Recreate$' "$TMP_DIR/manager-lease-migration.yaml"
assert_contains "value: \"${agent_image}\"" "$TMP_DIR/backend-session-manager-deployment.yaml"
assert_not_contains 'name: AGENTAPI_K8S_SESSION_CLI_IMAGE' "$TMP_DIR/backend-session-manager-deployment.yaml"

"$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set sessionPersistence.backend=s3 \
  --set sessionPersistence.s3.bucket=manager-sessions \
  --set sessionPersistence.s3.endpoint=https://s3.example \
  --set sessionPersistence.s3.accessKeyIdSecretRef.name=s3-credentials \
  --set sessionPersistence.s3.accessKeyIdSecretRef.key=access-key-id \
  --set sessionPersistence.s3.secretAccessKeySecretRef.name=s3-credentials \
  --set sessionPersistence.s3.secretAccessKeySecretRef.key=secret-access-key >"$TMP_DIR/manager-s3.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_BUCKET, value: "manager-sessions"' "$TMP_DIR/manager-s3.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_ACCESS_KEY_ID' "$TMP_DIR/manager-s3.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_S3_SECRET_ACCESS_KEY' "$TMP_DIR/manager-s3.yaml"

# A shared S3 block is inherited by enabled features, and EKS IRSA can supply
# credentials without static AWS_* environment variables.
"$HELM_BIN" template backend-irsa "$REPO_ROOT/backend/helm/agentapi-proxy" \
  --set api.objectStorage.enabled=true \
	--set api.workspace.enabled=true \
  --set api.s3.bucket=api-global \
  --set-string 'api.serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::123456789012:role/api-s3' \
  >"$TMP_DIR/backend-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_S3_BUCKET, value: "api-global"' "$TMP_DIR/backend-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_OBJECT_STORAGE_ENABLED' "$TMP_DIR/backend-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_WORKSPACE_ENABLED' "$TMP_DIR/backend-s3-irsa.yaml"
assert_not_contains 'name: AGENTAPI_WORKSPACE_S3_BUCKET' "$TMP_DIR/backend-s3-irsa.yaml"
assert_contains 'eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/api-s3' "$TMP_DIR/backend-s3-irsa.yaml"
assert_contains 'automountServiceAccountToken: true' "$TMP_DIR/backend-s3-irsa.yaml"
assert_not_contains 'name: AWS_ACCESS_KEY_ID' "$TMP_DIR/backend-s3-irsa.yaml"

"$HELM_BIN" template manager-irsa "$REPO_ROOT/chart/session-manager" \
  --set s3.bucket=manager-global \
  --set workspace.enabled=true \
  --set-string 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::123456789012:role/manager-s3' \
  >"$TMP_DIR/manager-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_S3_BUCKET, value: "manager-global"' "$TMP_DIR/manager-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_WORKSPACE_ENABLED, value: "true"' "$TMP_DIR/manager-s3-irsa.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_ENABLED, value: "false"' "$TMP_DIR/manager-s3-irsa.yaml"
assert_contains 'eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/manager-s3' "$TMP_DIR/manager-s3-irsa.yaml"
assert_not_contains 'name: AWS_ACCESS_KEY_ID' "$TMP_DIR/manager-s3-irsa.yaml"

"$HELM_BIN" template manager-workspace-dedicated "$REPO_ROOT/chart/session-manager" \
  --set s3.bucket=manager-global \
  --set workspace.enabled=true \
  --set workspace.s3.bucket=workspace-only \
  --set workspace.s3.region=us-east-1 \
  >"$TMP_DIR/manager-workspace-dedicated.yaml"
assert_contains 'name: AGENTAPI_S3_BUCKET, value: "manager-global"' "$TMP_DIR/manager-workspace-dedicated.yaml"
assert_contains 'name: AGENTAPI_WORKSPACE_S3_BUCKET, value: "workspace-only"' "$TMP_DIR/manager-workspace-dedicated.yaml"
assert_contains 'name: AGENTAPI_WORKSPACE_S3_REGION, value: "us-east-1"' "$TMP_DIR/manager-workspace-dedicated.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_ENABLED, value: "false"' "$TMP_DIR/manager-workspace-dedicated.yaml"

"$HELM_BIN" template manager "$REPO_ROOT/chart/session-manager" \
  --set sessionPersistence.backend=volume \
  --set session.pvc.storageClass=fast \
  --set session.pvc.storageSize=20Gi >"$TMP_DIR/manager-volume.yaml"
assert_contains 'name: AGENTAPI_SESSION_PERSISTENCE_BACKEND, value: "volume"' "$TMP_DIR/manager-volume.yaml"
assert_not_contains 'kind: PersistentVolumeClaim' "$TMP_DIR/manager-volume.yaml"
assert_not_contains 'name: session-state' "$TMP_DIR/manager-volume.yaml"
