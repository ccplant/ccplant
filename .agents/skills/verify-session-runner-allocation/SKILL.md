---
name: verify-session-runner-allocation
description: Verify generation, lease, runner ownership, recovery, and runtime-start fencing for session runner allocations. Use whenever changing sessionrunner Allocation fields, ClaimNext, Acknowledge, Fail, RequeueUnstarted, MarkStarted, lease expiry, missing-runner recovery, or their persistence semantics.
---

# Verify session runner allocation

The user-facing promise is: one session runner allocation cannot be duplicated,
stolen by a stale lease holder, or requeued by delayed recovery after a newer
generation has been assigned.

Run from the repository root:

```bash
verification/session_runner_allocation/verify.sh
```

The command runs TLC 1.8.0 and the Go tests tied to the real allocation store
and recovery controller. Java, curl, mise, and network access for the first TLC
download are required. The downloaded jar is cached outside the repository.

## Reading a result

- `Model checking completed. No error has been found.` means every transition
  order in the stated finite model preserves lease and generation fencing.
- `CapturedRecoveryIsGenerationFenced` failing means a recovery captured for
  generation N changed a newer generation.
- `PendingHasNoLease` or `ActiveHasLease` failing means status and lease
  ownership disagree.
- `StartedGenerationIsCurrent` failing means a stale runtime generation was
  accepted as running.
- A Go failure identifies drift in the concrete CAS store or controller path.

For every TLC result, use `/statechart`. On failure it renders the shortest
counterexample in repository terms; on success it draws the verified state
chart. Do not weaken an invariant to make a failure pass. Determine whether the
implementation violates the promise or the model no longer describes the
intended allocation protocol.

## Code covered by the model

- `backend/internal/core/sessionrunner/types.go`: `Allocation`, `AllocationStatus`
- `backend/internal/core/sessionrunner/store.go`: allocation lifecycle methods
- `backend/internal/infrastructure/sessionrunner/kv_store.go`: `Enqueue`,
  `ClaimNext`, `Acknowledge`, `Fail`, `transitionLease`
- `backend/internal/infrastructure/sessionrunner/lifecycle.go`:
  `RequeueUnstarted`, `MarkStarted`
- `backend/internal/interfaces/controllers/session_pool_controller.go`:
  `reconcileMissingManagerRunnersInner`
- `backend/internal/interfaces/controllers/session_runtime_controller.go`:
  runtime generation authorization and `MarkStarted` call

The TLA+ model treats each compare-and-swap commit as atomic. It explores two
runners, two lease IDs, generations 1 through 3, and every ordering of claim,
acknowledge, runtime start, lease failure, expired lease reclaim, recovery
capture, and delayed recovery. The Go tests exercise the real Kubernetes-style
versioned store and controller behavior.

It does not prove liveness under permanent storage or network failure,
Kubernetes scheduling, notification delivery, token cryptography, multi-record
atomicity between runner and allocation records, or unbounded state sizes.

## Keeping the model synchronized

Last synchronized against implementation commit `c5ae7fd371ccf8e3ba990ad71781c2bfa7e9cf25`.

When covered code changes, compare its guards, CAS boundary, generation
increments, lease identity checks, and recovery inputs with
`verification/session_runner_allocation/SessionRunnerAllocation.tla`. Update
the model and Go tests for intended behavior, rerun the verifier, and move the
synchronization commit forward only after confirming the model describes the
code at that commit.

Before trusting changes to this skill, prove it can fail. On a scratch change,
remove the `a.Generation != generation` rejection from
`Store.RequeueUnstarted`, run the verification command, and confirm
`TestStaleRecoveryCannotRequeueNewGenerationForSameRunner` fails. Restore the
guard, then rerun the full command until TLC and Go both pass.

The complementary model in `verification/session_allocation_grants` checks request, assignment and generation changes between authorization and commit. Run its verify.sh when these checks change.
