---
name: verify-provision-request
description: Verify exclusive claim, owner- and generation-checked status updates, terminal session effects, and replacement requeue. Use when changing ProvisionRequest, ConnectProvisioner, ClaimProvisionRequest, UpdateProvisionRequestStatus, or their Secret persistence.
---

# Verify provision requests

Run `verification/provision_request/verify.sh` from the repository root. It runs TLC 1.8.0 with Java 21 for Kubernetes and Native, checks counterexamples for broken guards, and runs the Go regression tests. Interpret TLC results with the pstack `/statechart` skill. Run the catalog scenario `api.session.provision-request-state-machine` against the PR's Kubernetes Session Manager for the real API and Kubernetes resourceVersion contract.

## Coverage

- `backend/internal/infrastructure/services/provisioner_requests.go`: `claimableBy`, `claim`, `advance`, `ConnectProvisioner`, `ClaimProvisionRequest`, `UpdateProvisionRequestStatus`, `mutateProvisionRequest`, `createProvisionRequest`. A claim uses the Secret read with its resourceVersion. A conflicting update is discarded and its operation re-evaluates the fresh request. Connect changes a ready request only for a different, nonblank Pod name, issues a fresh request ID, and reserves the new request for that Pod.
- `backend/internal/infrastructure/services/kubernetes_session_manager.go`: `watchSession`, `watchStockSession`, and `RefreshRunnerSessionStatus` consume committed results through `applyProvisionRequestStatus` in `provisioner_requests.go`. The per-session mutex and persisted transition time prevent duplicated or out-of-order projection in each live session object.
- `backend/internal/infrastructure/services/native_session_manager.go`: `ConnectProvisioner`, `ClaimProvisionRequest`, `UpdateProvisionRequestStatus`. The mutex covers the transition and session update. Connect only checks existence.
- `ExclusiveClaim` prohibits multiple claim successes for a generation. Two Pod actors can both read pending, but a stale Secret update must conflict. Weakening the pending guard also lets a second Pod claim an already claimed request.
- `OwnerOnly` prohibits a report from a different Pod. Removing the owner guard allows a second Pod to report for the claim winner.
- `TerminalOnce` prohibits multiple terminal transitions or effects for one generation. Without the terminal guard a retry commits another terminal result. Without the projection guard a waiter and the status handler can both apply the same committed result.
- `TerminalMatches` and `TerminalDelivered` require the committed terminal outcome to be applied to the session under the completion assumption below.
- `ConditionalRequeue` prohibits a same-Pod reconnect from reopening ready. The bounded model explores one replacement and stale operation snapshots across the replacement.

The model explores two provisioners, one live session object, and up to two generations of one request. Kubernetes separates the Secret commit from the reporting handler and the terminal observer. The version orders projected results in the model. The implementation uses the strictly increasing persisted transition time. Liveness assumes a matching session exists and a committed report reaches its projection, or a newer generation supersedes it. A manager crash or an ambiguous write response can delay application until an observer reads the committed result. The model abstracts replica-local object restoration, delivery across replicas, payloads, independent session writers, and the session-scoped authentication token. The Go guard compares Pod names presented by callers already authenticated to that session. The successful ready action abstracts Kubernetes' existing running-status preservation.

Compare the coverage above with the code and run the regressions before advancing the sync commit. If a trace occurs only because a model action treats two Go/Kubernetes operations as atomic, correct that action. If a trace follows legal code operations, reproduce it in the Go or API regression and fix the guard or its persistence boundary.

Sync commit: c5ae7fd371ccf8e3ba990ad71781c2bfa7e9cf25

The complementary model in `verification/session_allocation_grants` checks request, assignment and generation changes between authorization and commit. Run its verify.sh when these checks change.
