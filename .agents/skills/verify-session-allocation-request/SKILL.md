---
name: verify-session-allocation-request
description: Verify exclusive claiming and guarded completion for local and external session allocation requests. Use whenever changing sessionallocation Status or AllocationResult, claimNextSessionAllocation, claimNextExternalSessionAllocation, CompleteSessionAllocation, CompleteExternalSessionAllocation, DeletePendingSessionAllocation, or allocation Secret persistence semantics.
---

# Verify session allocation requests

The user-facing promise is: one allocation request cannot be handed to two
allocator workers, completed before it is claimed, or marked assigned without
the concrete allocated session ID.

Run from the repository root:

```bash
verification/session_allocation_request/verify.sh
```

The command runs TLC 1.8.0 and focused Go tests against the Kubernetes Secret
implementation. Java, curl, mise, and network access for the first TLC download
are required; the jar is cached outside the repository.

## Reading a result

- `AtMostOneClaimer` means a pending request crossed the claim boundary once.
- `AssignedHasAllocatedSession` means every assigned result identifies the
  concrete session.
- `UnassignedHasNoAllocatedSession` rejects an allocation ID appearing before
  successful completion.
- `CompletionRequiresClaim` rejects assigned/error completion from pending.
- A Go test failure identifies drift in the real Secret selector, status guard,
  resource-version update, or completion validation.

For every TLC result, use `/statechart`. On failure it renders the shortest
counterexample in repository terms; on success it draws the verified state
chart. Do not weaken an invariant to make a failure pass. Decide whether the
implementation violates the promise or the model no longer describes the
intended protocol.

## Code covered by the model

- `backend/internal/core/sessionallocation/types.go`: `Status`,
  `AllocationRequest`, and `AllocationResult`
- `backend/internal/infrastructure/services/session_allocator.go`:
  `saveSessionAllocation`, `claimNextSessionAllocation`,
  `claimNextExternalSessionAllocation`, `CompleteSessionAllocation`,
  `CompleteExternalSessionAllocation`, and `DeletePendingSessionAllocation`
- `backend/internal/infrastructure/services/session_allocator_test.go`: claim
  exclusivity and completion transition tests

The model treats each successful Kubernetes Secret resource-version update as
atomic. It explores two requests, two allocators, and every ordering of claim,
assigned/error completion, and deletion. It does not prove liveness under
permanent storage/network failure, notification delivery, allocation work
inside a selected manager, cleanup of a crashed allocator, or unbounded sizes.

## Keeping the model synchronized

Last synchronized against implementation commit
`c5ae7fd371ccf8e3ba990ad71781c2bfa7e9cf25`.

When covered code changes, compare the pending-only claim selector, status
recheck, Kubernetes resource-version update, completion source/target guards,
and assigned-session-ID requirement with
`verification/session_allocation_request/SessionAllocationRequest.tla`. Update
the model and Go tests for intended behavior, rerun the verifier, and move the
synchronization commit only after confirming the model describes the code at
that commit.

Before trusting changes to this skill, prove it can fail. On a scratch change,
allow `claimNextSessionAllocation` to select `allocating` requests again, run
`TestSessionAllocationCannotBeClaimedTwice`, and confirm it fails. Restore the
pending-only selector and rerun the full verification command until TLC and Go
both pass.

The complementary model in `verification/session_allocation_grants` checks request, assignment and generation changes between authorization and commit. Run its verify.sh when these checks change.
