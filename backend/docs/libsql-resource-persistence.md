# SQL resource persistence

The application repository interfaces continue to define the persistence
boundary. Kubernetes deployments implement those interfaces with Secrets and
ConfigMaps. When `kv_store.backend` is `libsql`, `libsql-encrypted`, or
`postgres-encrypted`, the
Kubernetes compatibility adapter now routes each repository resource to a
dedicated SQL table instead of putting all application data in `agentapi_kv`.

The resource tables are:

- `agentapi_settings`, `agentapi_credentials`, and `agentapi_user_files`
- `agentapi_shares`, `agentapi_team_configs`, and `agentapi_user_team_mappings`
- `agentapi_personal_api_keys`, `agentapi_api_tokens`, and `agentapi_local_users`
- `agentapi_sandbox_policies` and `agentapi_sandbox_domains`
- `agentapi_session_routes` and `agentapi_session_profiles`
- `agentapi_webhooks`, `agentapi_webhook_deliveries`, `agentapi_slackbots`, and `agentapi_schedules`
- `agentapi_audit_events` and `agentapi_session_ttl_deletions` (both legacy and v2 TTL records)
- `agentapi_esm_frames`, `agentapi_esm_request_owners`, `agentapi_esm_commands`, `agentapi_esm_connections`, and `agentapi_esm_command_acks`
- `agentapi_codex_auth_attempts` and `agentapi_codex_auth_locks`
- `agentapi_system_settings`
- GitHub connection, identity, principal, OAuth state, and broker lease tables
- Google connection, identity, and OAuth state tables
- One-time Secrets, tasks, memories, Antigravity auth attempts, Slack
  identities and channel caches, managed Slack workspaces, worker settings,
  system add-ons, profile graph revisions, and notification subscriptions

Each table has its own primary key and ownership index. The stored document is
kept in the Kubernetes-compatible representation so the repository behavior,
envelope encryption, and Kubernetes/libSQL replication remain identical.
Version columns retain optimistic concurrency semantics.

Dedicated libSQL resource tables have a fixed Kubernetes object kind, so they do not
store a redundant `kind` column and use `(namespace, key)` as their primary
key. The `agentapi_extension_records` table can contain both Secrets and ConfigMaps and
therefore retains `kind` and the `(kind, namespace, key)` primary key. Startup
migration rebuilds older dedicated tables without `kind` while preserving all
rows and versions.

Frequently queried ownership and routing labels are also materialized into SQL
columns instead of relying on `json_extract(metadata, ...)` expression indexes:

- `principal_id` stores the owning principal. User and team IDs share this
  column because IDs are globally unique; `resource_scope` records behavior,
  not an identity namespace.
- `creator_id` is only used where a team-owned resource also needs to be found
  by the user who created it.
- `slack_channel` and `slack_thread_ts` support session-route reuse lookups.

The libSQL query builder maps the corresponding Kubernetes label selectors to
these columns. Resource tables only create indexes for columns used by that
resource, while the fallback table indexes every materialized query column.
Existing rows are backfilled once during startup, and subsequent writes update
the document metadata and materialized columns together.

## Compatibility and migration

On first startup, libSQL renames an existing `agentapi_kv` table to
`agentapi_extension_records` before accessing its rows. Classified rows then
move to their resource tables in transactions that preserve version, ownership
scope, metadata, stored value, and update timestamp. Extension records without
a registered resource mapping stay in `agentapi_extension_records`.

Reads and bounded list operations cover both the resource tables and the
extension table. Stop all old writers before the first upgraded process
connects, then start all writers on the upgraded release. Older processes
still expect the legacy table name.

## PostgreSQL and encrypted SQL-to-SQL migration

PostgreSQL uses the libSQL resource registry to route documents into independent
tables. Each dedicated table has a fixed Kubernetes kind and a primary key of
`(namespace, key)`. Generic Kubernetes compatibility objects are stored by
kind in `agentapi_secrets` and `agentapi_config_maps`.

The first upgraded process copies rows from either legacy layout (a single
table or a partitioned parent) into the resource tables and drops the old
parent, named `agentapi_kv` or `agentapi_records`, in the same transaction. It preserves versions, timestamps,
ownership scopes, metadata, and encrypted values. The migration takes an
exclusive lock on the old table and needs space for the staged rows and new
tables. Stop old PostgreSQL writers before the first upgraded process
connects, then start the remaining writers on the upgraded release. The old
PostgreSQL backend requires the retired table and cannot use the new schema.

PostgreSQL is available only as `postgres-encrypted`; there is deliberately no
plaintext `postgres` mode. Values use the same envelope format and key
providers as `libsql-encrypted`, so migration decrypts with the source keyring
and re-encrypts with the destination keyring. The database URL is a normal
PostgreSQL connection string. Production deployments should also require TLS,
for example with `sslmode=verify-full`.

For a `libsql-encrypted` to PostgreSQL migration, configure both keyrings:

```sh
agentapi-proxy kv-store migrate \
  --primary-backend libsql-encrypted \
  --primary-database-url "$LIBSQL_DATABASE_URL" \
  --primary-encryption-active-key-id "$LIBSQL_KEY_ID" \
  --primary-encryption-keys-json "$LIBSQL_KEYS_JSON" \
  --secondary-backend postgres-encrypted \
  --secondary-database-url "$POSTGRES_DATABASE_URL" \
  --encryption-active-key-id "$POSTGRES_KEY_ID" \
  --encryption-keys-json "$POSTGRES_KEYS_JSON"
```

Swap the primary and secondary backends and their key settings to migrate back
to `libsql-encrypted`. Follow with `kv-store verify`, using its matching
primary and secondary encryption flags.

## Migrating from Kubernetes

`kv-store migrate` reads application-owned Secrets and ConfigMaps from the
Kubernetes backend, reconstructs their canonical labels, and writes them
through the destination store. For a `libsql-encrypted` destination, the
command requires an active encryption key ID and key configuration. It fails
before copying records when either is missing; it never silently falls back to
plaintext libSQL.

```sh
agentapi-proxy kv-store migrate \
  --primary-backend kubernetes \
  --secondary-backend libsql-encrypted \
  --secondary-database-url "$DESTINATION_DATABASE_URL" \
  --secondary-auth-token "$DESTINATION_AUTH_TOKEN" \
  --destination-namespace agentapi-ui \
  --encryption-provider cloud-kms-branch-scoped \
  --encryption-active-key-id production \
  --encryption-keys-json "$DESTINATION_KMS_KEYS"
```

Run with `--dry-run` first. Before the actual copy, deploy this release to every
API replica with the source configured as `primary`, the destination configured
as `secondary`, and replication mode `rollback`. Reads continue to use the
primary while new creates, updates, and deletes are written to both stores.
Then run `kv-store migrate` as a separate Job or operator CLI; the Helm chart no
longer runs migration in an API init container.

The runtime replication path and migration CLI share short-lived per-record
locks in the secondary store. Once a lock is acquired, migration re-reads the
primary record before copying it. Consequently, a concurrent update is copied
at its latest value and a concurrent delete cannot be undone by stale backfill.
Do not begin the CLI while older API replicas that do not participate in this
locking protocol are still serving writes.

Afterward, run `kv-store verify` with the corresponding primary and secondary
encryption configuration. A write between the verifier's two scans can produce
a transient mismatch, so retry verification while traffic is active. The
migration is restart-safe: identical destination values are skipped, while
different existing values fail as conflicts unless an operator explicitly
selects `--overwrite`. `--overwrite` is also protected by the per-record lock.

The integration test covers every dedicated resource mapping from a
Kubernetes source through an encrypted libSQL destination. It asserts that
each raw SQL value is an `agentapi-kv-envelope/v1` envelope, decrypts to the
original Kubernetes document, lands in its dedicated table, and leaves no
classified row in the fallback table.

### Backfilling explicitly named Secrets

Operational Secrets that are intentionally read through the application KV
client but do not carry an application-resource label can be copied explicitly.
To copy between the configured stores, pass `--from` and `--to` together.
Each store uses its own `AGENTAPI_KV_STORE_PRIMARY_*` or
`AGENTAPI_KV_STORE_SECONDARY_*` environment settings, including encryption.
The destination must be Kubernetes or an encrypted database.

```sh
ccplant-server kv-store backfill-secret SECRET_NAME \
  --namespace APPLICATION_NAMESPACE \
  --from secondary --to primary --dry-run
```

Swap `primary` and `secondary` to copy in the other direction.
Without these selectors, the command copies from Kubernetes. When the
destination URL comes from the primary or secondary environment settings,
the command uses that store's backend. An explicit `--database-url` or
a URL with no backend configured uses encrypted libSQL.

Run a dry run first:

```sh
ccplant-server kv-store backfill-secret agentapi-worker-slack-default \
  --namespace agentapi-ui-dev \
  --database-url "$DESTINATION_DATABASE_URL" \
  --auth-token "$DESTINATION_AUTH_TOKEN" \
  --encryption-provider cloud-kms-branch-scoped \
  --encryption-active-key-id production \
  --encryption-keys-json "$DESTINATION_KMS_KEYS" \
  --dry-run
```

Remove `--dry-run` to copy the Secret. Identical destination values are
skipped. A different existing value is reported as a conflict unless
`--overwrite` is supplied. The source Secret is never modified or deleted.
