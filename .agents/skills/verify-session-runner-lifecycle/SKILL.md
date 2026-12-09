---
name: verify-session-runner-lifecycle
description: Verify runner claim ownership, retirement tombstones, delayed registration fencing, and pre-start recovery. Use whenever changing RunnerStatus, CreateRunner, ClaimNext, transitionLease, RetireRunner, RequeueUnstarted, runner inventory reconciliation, or draining retention.
---

# Verify session runner lifecycle

Run `verification/session_runner_lifecycle/verify.sh` from the repository root.
It must finish with TLC reporting no errors and the targeted Go tests passing.

## Property and harm

One runner may own at most one active allocation, and a runner that entered
`draining` may never claim work or be revived by a delayed registration. A
violation can execute two sessions on one Pod or send new work to a Pod being
deleted.

## Code-to-model map

- `Claim` models the runner CAS from `idle` to `claiming` in `ClaimNext` and
  the allocation lease write that follows it.
- `Acknowledge` models `transitionLease` moving the allocation to `claimed`
  and the runner from `claiming` to `running`.
- `RequeueBeforeStart` models `RequeueUnstarted`; the allocation returns to
  `pending` before the recovery-specific runner fence is written.
- `FenceRecoveredRunner` moves an unowned `claiming` or `running` runner to the
  durable `draining` tombstone after generation-fenced recovery.
- `Retire` models `RetireRunner` writing a durable `draining` tombstone.
- `DelayedRegister` models `CreateRunner` conflicting with that tombstone.

The model has one runner and two allocations. It checks all orderings within
that bound. It excludes permanent storage failures, tombstone garbage
collection after its retention window, Kubernetes behavior, and liveness.

## Interpreting failures

Read a TLC invariant violation as the shortest event sequence from `Init` to
the bad state. Translate `Claim(a1)` and similar steps to the mapped store
methods above. `/statechart` is preferred when that skill is available; if it
is not, report the TLC trace directly in repository terms.

If intended code behavior changes, update the model and tests together. Do not
weaken an invariant merely to make TLC pass. Confirm that each modeled action
still matches the atomic boundary in the implementation.

## Mutation check

Before handing off a material change, make a scratch mutation that removes the
runner `idle -> claiming` CAS or allows `RetireRunner` from `claiming`. TLC or a
targeted Go regression must fail. Revert the scratch mutation and rerun the
command to a clean pass.

## Coverage record

Covered files:

- `backend/internal/core/sessionrunner/types.go`
- `backend/internal/infrastructure/sessionrunner/kv_store.go`
- `backend/internal/infrastructure/sessionrunner/lifecycle.go`
- `backend/internal/interfaces/controllers/session_pool_controller.go`

Last synchronized commit: `050c68d2fd9f23a9508f6d1d40ee74a4d0aa4614`.
Move this commit forward only after confirming the model still describes the
implementation and the verification passes.
