---
name: verify-libsql-connection-lifecycle
description: Verify bounded libSQL pooling, synchronous Hrana stream closure, safe stream reuse, and the aggregate server connection budget. Use whenever changing libsqlpool, the libSQL client replacement, Hrana ResetSession/Close behavior, repository constructors, pool counts, replica counts, or SQLD_MAX_CONCURRENT_CONNECTIONS.
---

# Verify libSQL connection lifecycle

Run this skill after any change that can alter how many remote libSQL streams
exist or when they are reused and closed.

## Promise being checked

Every server-side Hrana stream is owned by a bounded physical pool connection,
and the default five-pool deployment can use at most 80 of libsql-server's 128
connection permits. A violation recreates `429 DbCreateTimeout` under load.

## Covered implementation

- `backend/internal/infrastructure/libsqlpool/pool.go`: remote maximum open and
  idle connections and idle lifetime.
- `backend/internal/infrastructure/kvstore/libsql.go`: primary KV pool setup.
- `backend/internal/infrastructure/repositories/libsql_usage_repository.go`:
  usage pool setup.
- `backend/internal/infrastructure/repositories/libsql_session_count_repository.go`:
  session-count pool setup.
- `backend/go.mod`: replacement of the upstream driver with the CCPlant fork.
- the resolved `ccplant/libsql-client-go` replacement: stream reuse,
  expired-stream retry, synchronous `ResetSession`, and five-second bounded
  physical close.

The driver replacement is verified by running its Hrana lifecycle tests rather
than matching a commit string. The model was synchronized with product commit
`1735d82ae86cc1f49287b3051bf60088d7511b07`. Move this commit forward only
after comparing every covered transition with the implementation and rerunning
both the passing and mutation checks.

## Run

From the repository root:

```bash
./scripts/verify-libsql-connection-lifecycle.sh
```

The script pins TLA+ tools v1.7.4 by SHA-256, checks the production synchronous
close model, then enables the old asynchronous-close transition and requires a
`StreamsOwnedByPhysical` counterexample. The second run is evidence that the
model can detect the bug it guards.

Read every TLC counterexample with the `/statechart` skill. Describe its
shortest path using these code terms: open physical connection, begin close,
finish close, and reuse stream. When TLC passes, use `/statechart` to render the
state transitions if a reviewer needs a diagram.

## Keeping model and code aligned

The model treats each `database/sql` pool operation and each driver close
acknowledgement as an atomic transition. Update the model when code changes
that boundary. In particular:

- update `PoolCount` when a default role adds or removes a libSQL handle;
- update `MaxOpenPerPool` with `RemoteMaxOpenConnections`;
- update `ServerLimit` with the deployed `SQLD_MAX_CONCURRENT_CONNECTIONS`;
- keep `AsynchronousCloseAndReuse` disabled only while driver reuse cannot
  proceed before close acknowledgement;
- retain the mutation configuration and require it to fail.

If production intentionally permits asynchronous close again, do not merely
weaken `StreamsOwnedByPhysical`. Model orphan-stream expiry and reserve those
permits explicitly in `ServerCapacity` first.

## Scope and limits

The check exhaustively covers all aggregate connection counts from zero through
the configured 80-connection application budget, including every ordering of
open, safe close, close acknowledgement, reuse, retirement, and plain CRUD.
It assumes five pools and one replica of each default role. It does not prove
network delivery, SQL correctness, libsql-server internals, Kubernetes replica
counts, or that a customer preserved the default server limit. Those require
deployment-budget validation and integration tests.
