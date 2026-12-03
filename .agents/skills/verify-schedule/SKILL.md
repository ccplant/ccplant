---
name: verify-schedule
description: Verify persisted schedule execution admission, expiry, finalization and terminal one-shot behavior. Use when changing schedule status, PendingExecution, manual triggers, scheduled /start or worker control scheduling.
---

# Verify Schedule

Run `verification/schedule/verify.sh` from the repository root. It runs TLC 1.8.0 for one-shot and recurring schedules, checks seven deliberate mutations, and executes the Go schedule regressions. It requires mise, a Java 21 runtime and Go 1.26.

A schedule can admit a new run only when active. Each execution ID gets at most one dispatch and one history record. An admitted one-shot cannot dispatch again if the first result is lost. A completed one-shot may admit a new manual execution only when a concrete session reached a known terminal runtime failure and the persisted record is explicitly retryable. After the claim is replaced, the former lease holder cannot start or finalize it.

## Code and model correspondence

| Model step | Code |
| --- | --- |
| Due | `backend/internal/modules/schedule/types.go` `IsDue` and `cron.go` `CalculateNextExecution` |
| Claim, Reclaim, Expire | `kubernetes_manager.go` `claimSchedule` commits the Secret resourceVersion and preserves both IDs and admission state on reclaim |
| Begin | `BeginClaim` consumes `AwaitingStart` with the same conditional write. `SessionController.StartSession` calls it before session creation or reuse. The local `Worker.executeSchedule` uses the same admission rule. |
| Manual claim and begin | `Handlers.TriggerSchedule` calls `BeginManualExecution`, which checks the snapshot and saves the already-consumed claim before invoking the launcher. Completed one-shots are reopened only for a failed, explicitly retryable execution with a concrete session ID. |
| Finalize | `FinalizeClaim` checks execution ID and lease expiry, saves history and status together, and treats a retry of the latest finalized execution as a no-op |
| Edit, ReadEdit | `Handlers.UpdateSchedule` reads then writes through `KubernetesManager.Update`. A stale resourceVersion or a completed-to-active transition is rejected. |

TLC checks one schedule, two fresh execution IDs and two lease holders per execution. UUID uniqueness is assumed, and time is abstracted to due and expired flags. Conditional writes linearize at the Secret update. Failed CAS attempts and idempotent retries leave state unchanged. The model counts admission as a potential session launch or reuse effect, including when its response is lost. It does not model session runtime, cron arithmetic, HTTP delivery, deletion, indefinite progress, or mixed API versions during rollout. Go tests exercise the API guards, history, and optimistic concurrency with a resourceVersion-aware test client. A claim created before the admission field existed is treated as potentially dispatched.

## Read the results

The normal model must pass in both modes. Each mutation must violate the expected invariant:

- `inactive` allows a paused or completed schedule to admit a new run.
- `replay` allows the same admitted lease to authorize another dispatch.
- `reset-admission` restores consumed permission at lease expiry.
- `retry-unknown` opens a new one-shot run after the previous dispatch had an unknown outcome.
- `unfenced` and `unfenced-finalize` let a replaced holder mutate an execution.
- `stale-edit` allows an old active snapshot to overwrite a completed one-shot.

Use the pstack `/statechart` skill to read the shortest counterexample for each failure and inspect the state chart for a passing model. For an unexpected result, follow the action-to-code mapping above to establish whether a guard or atomic write changed. Confirm that the corresponding Go regression also detects a scratch change to the guard before accepting a revised model.

The model was synchronized with schedule implementation commit `6bf1fa502296afd82404d9adeeafb148cf867a5e`. After intentional changes, run the verifier and update the synchronization record to the reviewed implementation commit. The live API scenarios are `api.integration.schedule-state-machine`, `api.integration.scheduled-session-admission`, and `api.integration.scheduled-session-runtime-failure`.
