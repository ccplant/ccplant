# XSM-05 Scheduled Session Admission

This model composes SM-09 persisted schedule execution admission with the
SM-04 session lifecycle. It covers worker/cron claims, manual admission,
lease expiry and reclaim, create/start success and failure, runtime-readiness
outcome consistency, one-shot finalization, pause/delete races, and terminal
session deletion fencing.

Implementation correspondence:

- `Schedule.IsDue`, `ClaimDueSchedules`, and `claimSchedule` implement due
  selection and the resource-version-linearized cron claim.
- `BeginManualExecution` atomically reserves and consumes a manual admission.
- `BeginClaim` consumes `AwaitingStart` before either session creation or
  reuse; `SessionController.StartSession` performs the same operation for a
  remote worker execution token.
- `LaunchUseCase.Launch` and `SessionManager.CreateSession` implement the
  modeled `absent -> creating -> running | error` side effect.
- `runtimeReady` records whether an execution reached a usable runtime.
  `SuccessRequiresRuntimeReady` rejects a schedule result that reports success
  after only accepting a `creating` session. This exposes failures such as a
  missing `agent.sock` instead of masking them behind dispatch acceptance.
- `FinalizeClaim` checks execution ID and lease expiry and records one history
  entry. An admitted one-shot becomes terminal; only a concrete session that
  reached a known terminal runtime failure may be manually retried with a new
  execution ID. Unknown dispatch outcomes remain closed against duplication.
- `Update`, `Delete`, and the resource version fence linearize pause/delete
  against admission. A pause/delete after admission may not revoke the
  already-consumed permission, but it cannot admit another execution.
- `KubernetesSession.canSetStatusLocked` fences stale status delivery after
  `terminating/terminated`.

Run `./verification/scheduled_session_admission/verify.sh`. The normal model
is checked for both one-shot and recurring schedules. Mutations deliberately
admit inactive/deleted schedules, create before admission, replay dispatch,
reset consumed admission on reclaim, retry an unknown one-shot outcome, accept stale
finalization, report success before runtime readiness, or revive a terminated
session. Each must violate its named invariant. The model abstracts UUID
uniqueness, cron arithmetic, Kubernetes transport errors, and unbounded
histories; those boundaries are exercised by the linked Go and live E2E
regressions.
