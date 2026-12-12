# Sandbox count mode domain discovery design

## 1. Background

Network sandbox count mode is intended to let an operator observe the domains a
session would allow or deny before enforcing a policy. The execution plane
already exposes the NFA domain log through the provisioner, the private Session
Manager API, and `GET /sessions/{sessionId}/sandbox-domains`. A policy-level
collector also exists and feeds the sandbox policy screen.

The current composition leaves that path incomplete:

- the public API starts `SandboxDomainCollector` only when its Session Manager
  is the concrete in-process `*KubernetesSessionManager`;
- production uses the isolated Session Manager client, so the collector is not
  started even though that client implements domain reads;
- the collector skips sessions without `sandbox.policy_id`, which is exactly
  how the profile editor represents the implicit "no policy (count mode)"
  choice;
- sessions allocated to an External Session Manager exist in the public API as
  durable routes, not in the API's configured Session Manager inventory, so a
  public session ID must be resolved to its remote runtime ID before reading;
- `SandboxDomainsButton` can read a live session directly but is not mounted in
  any page;
- the response does not say whether count mode is active, so the UI calls the
  denied set "blocked" even when those requests were allowed and only counted.

With a libSQL backend, the current Kubernetes-shaped repository is already
indirectly persisted in `agentapi_sandbox_domains` through
`KubernetesAdapter`. That is an implementation accident rather than the desired
ownership boundary: domain discovery should depend directly on the application
datastore and should not require a Kubernetes client facade.

The result is that domain discovery appears empty in the production topology,
and an implicit count-mode session has no usable discovery entry point.

## 2. Goals

- Make policy-level domain aggregation work with both an in-process Kubernetes
  Session Manager and the isolated Session Manager used in production.
- Store discovered domains directly in the API-owned application datastore
  (libSQL in production), without routing repository operations through a
  Kubernetes client or Kubernetes compatibility adapter.
- Let a user inspect domains for a running sandboxed session even when it has no
  policy ID.
- Describe count-mode results accurately: denied means "would be denied", not
  "the request was blocked".
- Keep enforcement and discovery independent. A discovery failure must never
  relax, replace, or delay the policy installed in NFA.
- Preserve authorization at the public session and sandbox-policy resource
  boundaries.
- Remain safe during rolling upgrades where the API and Session Manager run
  adjacent versions.

## 3. Non-goals

- Persist domain history for a policy-less session after that session is
  deleted.
- Invent a synthetic sandbox policy for implicit count mode.
- Change NFA policy evaluation, iptables rules, or the meaning of its
  `allowed` and `denied` domain sets.
- Add sandbox support to native sessions.
- Turn discovery into a synchronous part of session readiness or provisioning.
- Introduce a second SQL connection pool or a sandbox-domain-specific database;
  discovery uses the existing application `kvstore.Store` lifecycle.

## 4. User-visible behavior

### Live session

Add the existing sandbox-domain action to the session chat header, next to the
share action. Opening it calls the session endpoint and shows one of these
states:

| Runtime state | UI |
| --- | --- |
| count mode | `許可判定` and `拒否判定（通信は許可）` tabs, plus a count-mode notice |
| enforcing mode | `許可済み` and `ブロック済み` tabs |
| older manager, mode unknown | neutral `許可判定` and `拒否判定` tabs |
| no network sandbox | the existing unsupported/unavailable message |
| native or unsupported manager | the existing unsupported message |

The action is shown for a session without requiring a policy ID. This is the
primary discovery flow for `ポリシーなし（count mode）`. Results are live
runtime data and disappear with the session.

The modal retains the existing "add selected domains to a policy" operation.
For a denied result in count mode, adding it to an allowlist permits it when the
policy is later enforced. For a denylist policy, the current operation removes
the selected domain from the denylist; the button copy must say which mutation
will occur instead of always saying `許可リスト更新`.

### Sandbox policy

`検出ドメインを確認` remains the cross-session view for sessions that reference
that policy. It is eventually consistent and updates within two collector
intervals. It does not show policy-less sessions because there is no durable
resource to own those observations.

## 5. Contracts

### Sandbox runtime summary

Introduce a small optional capability rather than expanding the core
`entities.Session` interface:

```go
type SessionSandboxRuntime struct {
    Enabled   bool
    CountMode bool
    PolicyID  string
}

type SessionSandboxRuntimeProvider interface {
    SandboxRuntime() (SessionSandboxRuntime, bool)
}
```

The boolean return distinguishes "known disabled" from "old implementation did
not report sandbox state". `KubernetesSession` derives the value from its
immutable creation request. The remote session derives it from the private
Session Manager DTO.

Keep the existing `sandbox_policy_id` DTO field for rolling compatibility and
add an optional summary:

```json
{
  "sandbox_policy_id": "policy-id",
  "sandbox": {
    "enabled": true,
    "count_mode": true,
    "policy_id": "policy-id"
  }
}
```

During a mixed-version rollout:

- a new API with an old manager continues to use `sandbox_policy_id` for policy
  aggregation and treats count mode as unknown in the UI;
- an old API ignores the new `sandbox` field from a new manager;
- absence of the summary never means that sandboxing is disabled.

### Public session-domain response

Extend `GET /sessions/{sessionId}/sandbox-domains` additively:

```json
{
  "allowed": ["api.example.com"],
  "denied": ["telemetry.example.com"],
  "sandbox": {
    "enabled": true,
    "count_mode": true,
    "policy_id": ""
  }
}
```

`sandbox` is omitted when the manager cannot report the mode. Existing clients
that only decode `allowed` and `denied` remain compatible. The endpoint obtains
domain data from `SessionSandboxDomainReader` and metadata from the selected
session; it does not trust client-supplied sandbox parameters.

For an externally routed session, the API authorizes the durable public route,
then sends the read over the existing outbound control tunnel using the remote
runtime ID. The immutable sandbox summary is persisted on the route when the
provision settings are resolved; the API never re-reads a mutable profile to
describe a running session. The private Session Manager endpoint remains
protected by the manager control channel and is not exposed to the browser.

## 6. Collector placement and abstraction

Run collectors in the public API process for both inventories:

1. the configured `SessionManager` plus `SessionSandboxDomainReader` for local
   or isolated-manager sessions;
2. `SessionRouteRepository` plus the outbound manager control tunnel for
   externally allocated sessions;
3. the shared datastore-backed sandbox-domain persistence repository.

Do not type-assert the manager to `*KubernetesSessionManager`. Both
`KubernetesSessionManager` and `sessionmanagerapi.Client` already satisfy the
first two capabilities.

Add an error-preserving optional list capability:

```go
type SessionContextLister interface {
    ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error)
}
```

The collector uses it when available and falls back to `ListSessions` for the
legacy in-process implementation. A list failure aborts that collection pass;
an empty list must not be inferred from an unavailable remote manager.

Refactor `SandboxDomainCollector` to accept interfaces:

```text
public API
  -> SessionManager / SessionContextLister
  -> SessionSandboxDomainReader
      -> isolated Session Manager private API
          -> provisioner /sandbox-domains
              -> NFA /domains
  -> sandbox domain repository
```

The routed collector performs the corresponding path through
`SessionRoute.RemoteSessionID`. It ignores legacy routes without immutable
sandbox metadata and sessions without a policy ID; those sessions remain
available through the live endpoint but have no durable policy aggregation
owner. Both collectors use bounded reads and merge into the same policy record.

The public API owns policy resources and their domain discovery records, so it
also owns the reconciliation loop and datastore repository. The Session
Manager only reports per-session runtime facts and never receives datastore
credentials.

## 7. Datastore ownership and schema

Replace `KubernetesSandboxDomainRepository` with
`KVStoreSandboxDomainRepository`, constructed directly from
`applicationKVStore` and the application namespace:

```go
domainRepo := repositories.NewKVStoreSandboxDomainRepository(
    applicationKVStore,
    namespace,
)
```

Do not construct this repository from `persistenceClient`. In a production
`libsql` or `libsql-encrypted` configuration, calls therefore go directly to
`kvstore.LibSQLStore` (through the configured encryption/authorization wrapper)
and use its existing bounded connection pool. Kubernetes remains a supported
`kvstore.Store` backend for development and migration, not a dependency of the
repository.

The Store record remains compatible with the existing data:

```text
kind:       configmap
namespace:  <application namespace>
key:        agentapi-sandbox-domains-<policy id>
labels:
  agentapi.proxy/type: sandbox-domains
  agentapi.proxy/policy-id: <policy id>
value:      Kubernetes-shaped JSON document with data["data.json"]
```

The existing label routes the record to the dedicated
`agentapi_sandbox_domains` libSQL table. Retaining the key and document format
means rows previously written through `KubernetesAdapter` are read directly by
the new repository without a data rewrite. The existing `kv-store-migrate`
mapping also continues to move legacy Kubernetes ConfigMaps into that table.

Define a storage-neutral `SandboxDomainRepository` port with `Get`,
`MergeObserved`, `ReplaceIgnored`, and `Delete`. Controllers and the collector
depend on that port; no controller imports the concrete KV or Kubernetes
repository type.

Domain observations are derived child data of a sandbox policy, not a separate
user-owned resource. Authorization is always checked against the parent policy
before `Get` or `ReplaceIgnored`; the collector runs as an internal system
operation. A policy ownership transfer keeps the same policy ID, so its child
record follows automatically. Policy deletion removes the child record first
and then deletes the policy. If parent deletion fails, only derived discovery
data was lost and the collector may rebuild it while the policy still exists;
if child deletion fails, the operation returns an error and leaves the policy
intact. Repeating the operation is idempotent.

`libsql-encrypted` and `postgres-encrypted` seal the record through the existing
encrypted Store wrapper. Plain `libsql` stores it as application data in the
clear, matching the backend's configured confidentiality contract. No domain
values are copied into labels or logs.

## 8. Collection and persistence semantics

For each pass:

1. List sessions once with the pass context.
2. Select sessions whose optional sandbox capability has a non-empty policy ID.
   During rolling upgrades, fall back to the existing `SandboxPolicyID()`
   capability.
3. Read domains with a five-second per-session timeout and bounded concurrency
   (maximum eight reads).
4. Group successful results by policy ID, reject malformed or overlong values,
   deduplicate exact NFA values, and sort before persistence. The collector does
   not reinterpret wildcard, IP, or CIDR syntax.
5. Merge successful observations into the existing record and preserve
   `ignored`. Discovery records are monotonic until an explicit future clear
   operation; a temporary session/read failure must not erase prior evidence.
6. Upsert once per policy and set `updated_at` only when that policy had at
   least one successful runtime read.

`MergeObserved` reads the latest Store record, unions the new values, and calls
`Store.Update` with that record's version. On `kvstore.ErrConflict`, it re-reads,
re-merges, and retries with bounded exponential backoff. Create races are
handled the same way after `Store.Create` returns conflict. This prevents two
API replicas from losing each other's observations while using libSQL's normal
optimistic version check. Leader election is not required for correctness,
although it may later be added to reduce duplicate runtime reads.

Bound each value to 253 bytes and each encoded record to 768 KiB. The byte
budget, rather than a SQL-specific row limit, keeps behavior identical across
libSQL and the Kubernetes Store used by migration/development. Existing values
win when the budget is reached; new values are accepted in sorted order until
space is exhausted, and a truncation counter/log tells the operator that the
discovery set is incomplete. Ignored values share the same budget but are never
silently dropped; `ReplaceIgnored` returns a validation error if the requested
document would exceed it.

Policy-less count-mode sessions are deliberately skipped by this durable
collector and remain accessible through the live session endpoint.

The collector starts immediately and then every 60 seconds. Shutdown cancels
the loop and in-flight reads through the server lifecycle context; do not use an
unowned `context.Background()` goroutine.

### Failure behavior

- Session listing fails: log once and perform no writes.
- One session read fails: retain previous data and continue other sessions.
- Repository read or write fails: leave the prior record intact and retry next
  pass.
- NFA returns no domains: record a successful empty observation only for a new
  policy record; never use it to clear accumulated history.
- Duplicate sessions or repeated passes: set union makes the update idempotent.
- Concurrent API replicas: atomic merge/retry preserves the union.
- Record limit reached: retain existing and ignored values, report truncation,
  and continue enforcement unchanged.

Discovery failures never affect session status, NFA policy, or network traffic.

## 9. UI details

Mount `SandboxDomainsButton` in `AgentAPIChat` and update its response type to
the additive contract above. The modal must:

- render domain values only as text;
- show count-mode explanatory copy before the tabs;
- use the labels in section 4;
- reset selected domains when the session ID or active tab changes;
- deduplicate the selected domains before a policy update;
- refresh the selected policy after an update so a second update cannot
  overwrite the first with stale policy data;
- preserve the current 501 and 503 messages and expose other API error text
  without leaking internal manager URLs.

The action may be visible for all sessions in the first release. This avoids
depending on eventually loaded session metadata and lets the endpoint remain
the authority. A later optimization may hide it only when sandbox state is
known-disabled.

## 10. Observability

Emit one structured summary per pass:

```text
sandbox_domain_collection sessions_seen=12 eligible=4 succeeded=3 failed=1 policies_updated=2 duration_ms=143
```

Per-session failures include session ID, manager mode, and a classified reason
(`unavailable`, `unsupported`, `timeout`, `invalid_response`) but never domain
lists, credentials, manager tokens, or internal response bodies. Add counters
for pass failures, session-read failures, policy upserts, merge conflicts, and
truncated values, plus a pass duration histogram.

## 11. Code changes

Expected implementation areas:

1. `internal/usecases/ports/repositories/session_repository.go`
   - add `SessionContextLister`, `SessionSandboxRuntime`, and provider capability.
2. `internal/infrastructure/services`
   - expose sandbox runtime state from Kubernetes sessions.
3. `internal/infrastructure/sessionmanagerapi`
   - add the optional DTO summary and implement the provider on remote sessions;
   - retain `sandbox_policy_id` compatibility.
4. `internal/app/sandbox_domain_collector.go`
   - depend on interfaces, support remote managers, use bounded reads, and make
     persistence monotonic and deterministic.
5. `internal/usecases/ports/repositories`
   - add the storage-neutral `SandboxDomainRepository` port.
6. `internal/infrastructure/repositories`
   - replace the Kubernetes-specific domain repository with a direct
     `KVStoreSandboxDomainRepository`; use Store version conflicts for bounded
     merge retries and retain the existing libSQL record routing contract.
7. `internal/app/server.go`
   - start the collector by capability rather than concrete type and bind it to
     server shutdown; construct the domain repository from
     `applicationKVStore`, not `persistenceClient`.
8. `internal/interfaces/controllers/session_controller.go` and OpenAPI
   - return the optional runtime summary with session domains.
9. `internal/interfaces/controllers/sandbox_policy_controller.go`
   - depend on the repository port and delete domain data before its parent
     policy.
10. `frontend/src/app/components/SandboxDomainsButton.tsx`
   - count-aware labels, safe update refresh, and state reset.
11. `frontend/src/app/components/AgentAPIChat.tsx`
   - mount the domain action in the session header.

No NFA, iptables, sandbox-policy evaluation, or provisioning-order change is
required.

## 12. Verification

### Unit and component tests

- Collector runs against a fake generic manager and a fake
  `SessionSandboxDomainReader`; no concrete Kubernetes type is required.
- Remote manager list failure performs zero repository writes.
- Policy-less sessions are skipped by policy aggregation.
- Successful reads are grouped, deduplicated, sorted, and merged with existing
  data while preserving ignored domains.
- A partial read failure does not erase previous observations.
- Concurrent repository merges preserve both observation sets, and the
  serialized-size cap never drops ignored or existing values.
- Direct repository tests against `LibSQLStore` prove that records land in
  `agentapi_sandbox_domains`, survive repository reconstruction, and reject a
  stale Store version without losing either merge input.
- Compatibility tests seed a record using the old Kubernetes-shaped adapter
  path and read/update it through `KVStoreSandboxDomainRepository` without a
  migration rewrite.
- Policy deletion removes its child domain record; repeated deletion and a
  missing child record are idempotent.
- Private DTO round trips enabled/count-mode/policy ID and remains compatible
  with the legacy policy-ID-only form.
- Public controller returns sandbox metadata when known and omits it when
  unknown.
- UI component tests cover count-mode labels, enforcing labels, unknown mode,
  501/503 states, and adding a selected domain to a policy.
- `AgentAPIChat` renders the domain action for a session.

### E2E

Extend `api.session.network-sandbox-enforcement` or add a dedicated scenario
under `e2e/scenarios/api` that runs against the preview topology with the
isolated Session Manager:

1. Start a session with sandbox enabled, count mode true, and no policy ID.
2. Generate a request that NFA classifies as denied but permits in count mode.
3. Poll `GET /sessions/{id}/sandbox-domains` and assert the domain is returned
   under `denied` with `sandbox.count_mode=true`.
4. Create a count-mode policy, start a second session referencing it, and
   generate a unique domain request.
5. Poll `GET /sandbox-policies/{policyId}/domains` for at most two collector
   intervals and assert the unique domain appears. This is the regression check
   for the remote Session Manager composition.
6. Delete both sessions and the policy in unconditional cleanup.

Add a frontend E2E scenario with mocked API responses that opens the action from
the chat header and verifies the count-mode wording. API E2E owns the real NFA
and Session Manager integration; frontend E2E owns the browser affordance.

After implementation, create a PR, deploy it with the `preview` skill, and run
the relevant API and frontend scenarios with the `qa` skill as required by the
repository workflow. Live E2E may be used when preview capacity is unavailable.

## 13. Rollout and rollback

Before deployment, run the existing Kubernetes-to-KV migration for installations
that are moving from a Kubernetes backend to libSQL. Installations already on
libSQL need no sandbox-domain rewrite because the old adapter used the same
table, key, label, and document format.

Deploy the Session Manager and API from the same preview version first, while
retaining the additive compatibility fields. Verify collector summaries,
policy-domain freshness, and direct `agentapi_sandbox_domains` persistence
before release. The new session UI is safe to release before or after the
manager field because it falls back to neutral wording.

Rollback requires only reverting the API/frontend version. New private DTO
fields are ignored by old readers, and the persistence format is unchanged.
The old Kubernetes-shaped repository can still reach the same libSQL rows
through `KubernetesAdapter`, so previously collected domains remain available.

## 14. Formal verification impact

This change does not alter the NS-01 enforcement lifecycle or a security
decision: discovery is a read-only, eventually consistent reconciliation path.
The key properties (no write after list failure, monotonic set union, ignored
preservation, and retry idempotence) are directly testable as pure collector
transitions. The existing network-sandbox formal model therefore does not need
to change. If a future clear/expiry operation makes the persistence transition
non-monotonic, model that reconciliation before implementation.
