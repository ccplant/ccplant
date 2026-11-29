---
name: verify-session-lifecycle
description: Verify Kubernetes Session (SM-04) deletion fencing and timestamp ordering. Use when changing KubernetesSession construction, SetStatus, SetStatusSilentAt, or NormalizeSessionStatus.
---

# Verify Kubernetes Session lifecycle

Run `verification/session_lifecycle/verify.sh` from the repository root. It runs bounded TLA+ with TLC 1.8.0 and the corresponding Go regressions. It requires mise, Go 1.26, Java 21 and curl for the first download.

- `DeletionNeverRegresses` means status observations cannot interrupt deletion or revive a terminated session. A counterexample starts deletion and then delivers a watcher result such as `running`.
- `StatusVersionNeverRegresses` means a previously accepted status timestamp cannot be replaced with an older one. A counterexample accepts a `creating` snapshot and then applies an older `active` event.
- `OnlyCanonicalStatus` means callers can observe only the public status vocabulary. A counterexample submits an unrecognized status directly to a setter.

Read each TLC result with `/statechart` for a chart or a shortest counterexample. To check that each invariant detects a break, use a scratch copy and toggle one of `FenceDeletion`, `FenceReplay`, and `RejectUnknown` to `FALSE` per run. Reproduce a product counterexample in the Go tests before changing either the model or production code.

## Code correspondence and bounds

- `backend/internal/infrastructure/services/kubernetes_session.go`: `NewKubernetesSession` initializes `creating` and a zero status timestamp. `SetStatus` and `SetStatusSilentAt` each mutate the status and its timestamp under one mutex. `canSetStatusLocked` fences the deletion states. An accepted same-status replay advances the timestamp without broadcasting; rejected steps stutter.
- `backend/internal/domain/entities/session_status.go`: `NormalizeSessionStatus` defines the accepted alphabet, including the `stable` alias.
- `backend/internal/infrastructure/services/kubernetes_session_manager.go`: `DeleteSession` sets `terminating` and `terminated`. `applyAgentRuntimeStatus` is a competing local caller. `consumeStatusEvents` rejects missing timestamps and calls the silent setter for loaded sessions.

TLC explores one in-memory session, three positive timestamp ranks and all canonical statuses, plus one alias and one unrecognized value. It permits any setter input because the setters allow recovery transitions and callers can race. It abstracts omitted replay timestamps as locally generated timestamps and abstracts away callbacks outside the mutex. The propagation skill covers additional Redis and replica paths. Delivery to unloaded replicas, SSE delivery guarantees, Kubernetes workload deletion, and the gap between the last checkpoint idle check and workload deletion require separate evidence.

Recheck the code correspondence whenever a covered function changes and update the synchronization record after the Go suite and TLC pass. The base implementation reviewed was `9885a14`, with the status timestamp and deletion guards introduced alongside this skill. Use `/maintain-formal-verification-skill` to reconcile model drift.
