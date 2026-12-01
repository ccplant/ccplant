# XSM-05 Scheduled Session Admission

This model composes SM-09 persisted schedule execution admission with the
SM-04 session lifecycle. It covers worker/cron claims, manual admission,
lease expiry and reclaim, create/start success and failure, one-shot
finalization, pause/delete races, and terminal session deletion fencing.

Implementation correspondence:

- `Schedule.IsDue`, `ClaimDueSchedules`, and `claimSchedule` implement due
  selection and the resource-version-linearized cron claim.
- `BeginManualExecution` atomically reserves and consumes a manual admission.
- `BeginClaim` consumes `AwaitingStart` before either session creation or
  reuse; `SessionController.StartSession` performs the same operation for a
  remote worker execution token.
- `LaunchUseCase.Launch` and `SessionManager.CreateSession` implement the
  modeled `absent -> creating -> running | error` side effect.
- `FinalizeClaim` checks execution ID and lease expiry, records one history
  entry, and makes every admitted one-shot terminal even when create/start
  returns an error or its result is unknown.
- `Update`, `Delete`, and the resource version fence linearize pause/delete
  against admission. A pause/delete after admission may not revoke the
  already-consumed permission, but it cannot admit another execution.
- `KubernetesSession.canSetStatusLocked` fences stale status delivery after
  `terminating/terminated`.

Run `./verification/scheduled_session_admission/verify.sh`. The normal model
is checked for both one-shot and recurring schedules. Mutations deliberately
admit inactive/deleted schedules, create before admission, replay dispatch,
reset consumed admission on reclaim, reopen a one-shot, accept stale
finalization, or revive a terminated session. Each must violate its named
invariant. The model abstracts UUID uniqueness, cron arithmetic, Kubernetes
transport errors, and unbounded histories; those boundaries are exercised by
the linked Go and live E2E regressions.
