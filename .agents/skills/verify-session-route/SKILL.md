---
name: verify-session-route
description: Verify public route ownership, Kubernetes Secret conditional updates and deletion, suspended proxy dispatch, and remote reconciliation. Use when changing SessionRouteRepository or the routed session status, proxy, or reconciliation paths.
---

# Verify Session route

Run from the repository root:

```sh
verification/session_route/verify.sh --mutations
```

For changes crossing KubernetesSession/Redis/replica/SSE, run
`verification/session_route_convergence/verify.sh --mutations`; it also invokes
this verifier.

TLC 1.8.0 checks the bounded route model. The runner also executes the linked Go tests. Java 21 and Go 1.26.11 come from mise. The first run downloads the TLC jar and caches it outside the worktree. Omit `--mutations` for a routine pass without the six counterexamples. Read TLC output with `/statechart` when available.

| Property | User-visible failure when it breaks | Code that decides it |
| --- | --- | --- |
| `OneRoute` | Two allocation attempts could route the same public ID to different workloads. | `KubernetesSessionRouteRepository.Save` creates one Secret per public ID. An existing key cannot be overwritten by a fresh route. An idempotent local alias retry can only reuse the same target. |
| `NoResurrection` | A late report could make a successfully deleted session visible again. | `Save` updates a loaded route using its Secret resourceVersion. `Delete` removes that key. A missing key makes the subsequent update fail. |
| `TimestampOrdered` | An old status could move the persisted clock and TTL deadline backwards. | `Save` compares against the timestamp on the loaded revision, then commits only with that revision. Metadata-only updates and equal timestamps for the same status are allowed. |
| `NoSuspendedForward` | An ordinary request could hit a workload that was released during suspend. | `routeToSession` reads the durable route using `GetFresh` and `routeToRemoteSessionRequest` uses the status from that decision. Ordinary traffic on suspended/resuming routes is interrupted, while the suspended path can issue a separate resume command. |
| `RuntimeConfirmsReadiness` | A route could report active while the agent socket still rejects requests. | `reconcileManagerSessionStatusesInner` in `session_pool_controller.go` does not finish direct-runtime startup or resume using manager inventory alone. A runtime observation supplies the active or running status. |
| `Converges` | A lost completion report could leave a route stuck running, or a missing workload could keep appearing in search. | `classifyRouteForReconcile`, `probeRouteRuntime`, `reconcileByLiveStatus`, and `finalizeReconciledRoute` in `session_route_reconciler.go`. |
| `SSETimestampOrdered` | A delayed route Pub/Sub event could move another replica's browser backwards or revive it after `terminated`. | `SessionController.deliverRemoteStatusEventLocal` remembers the greatest delivered timestamp and fences terminal state; the composed XSM-03 model covers this boundary. |

The model explores all orders for one public ID, two competing initial owner/remote pairs, two replica snapshot revisions, four advancing nonzero timestamps, and selected creation, workload and deletion states. `Read` and `Write` are separate. The atomic commit is the Secret Update with its resourceVersion precondition, including on the Kubernetes adapter backed by the application KV store. The proxy check is at the authoritative read used for the dispatch decision. Requests already admitted before a suspend can still be in flight. A settled probe takes one model step because the convergence check assumes a quiescent route with no competing status writes after the grace period and an eventually successful scheduled probe. It covers the runtime reporting idle and the tunnel manager definitively reporting the workload missing.

The Go tests cover the controller's resume boundary, preserved suspension after a delayed workload status, and the persistence API's stale revision, timestamp, and deletion paths. There is one create per public ID lifetime in the model. Allocation ownership prevents reuse of a runner in the pool path and is verified by the runner allocation skill. Reverse uniqueness for arbitrary legacy remote IDs, ordering of reports without source timestamps, time synchronization across replicas, permanent unreachability, and other reconciliation states are outside these bounds. The API E2E `api.session.route-state-machine` validates routed suspend, resume and deletion through a live external Session Manager.

The `upsert` mutation reproduces the former bug in the persistence protocol: a replica reads the route, another deletes it, and the first persists a status via Create. Other mutations bypass the create identity guard, timestamp comparison, suspended dispatch guard, runtime readiness requirement, or successful reconciliation. Each must fail the property named by the runner. To check the implementation guard, temporarily remove the timestamp rejection in `KubernetesSessionRouteRepository.Save`, run `TestSessionRouteSnapshotCannotOverwriteOrResurrect` in `backend/internal/infrastructure/repositories`, and confirm it detects the accepted older timestamp before restoring the guard. Likewise, removing the direct-runtime readiness check in `reconcileManagerSessionStatusesInner` must cause `TestManagerHeartbeatWaitsForDirectRuntimeReadiness` to fail in `backend/internal/interfaces/controllers`.

## Synchronization

Last synchronized against implementation commit `b46311e80fdfdf6e453f63594c76d72f37a5def5`. When the covered code changes, compare the new preconditions and atomic operations with the model, rerun the verifier, and update the sync commit only after confirming the model still describes the production behavior.
