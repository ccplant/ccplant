# XSM-08 Session restart coordination

This bounded model composes SM-04 session lifecycle, SM-24 restart/checkpoint/apply,
SM-06 provision requests, and SM-07 provisioner/runtime startup. It follows one
session through two configuration revisions and two provisioner actors.

| Model boundary | Implementation evidence |
|---|---|
| `BeginRestart` and owner/revision | `changeSessionRuntime` saves `Configuration` with optimistic `Version`, `Revision`, `RequestID`, and request hash |
| `AcquireSuspend` versus restart hold | `acquireSessionSuspendOwnership` and `setRestartPhase` update the same Service resourceVersion and now reject the competing live owner |
| checkpoint then settings | `PauseSession` pauses and checkpoints before `PrepareSessionResume` persists the complete settings Secret |
| provision generation and owner | `ClaimProvisionRequest` / `UpdateProvisionRequestStatus` require current request ID, Pod owner, and Secret resourceVersion |
| workload identity | replacement restart waits for the previous Deployment and Pods to disappear before `EnsureSessionWorkload` creates the next workload |
| runtime readiness | `waitRestartReady` accepts `ready` only for the active restart ID; `finishRestart` then clears the hold |
| failure/recovery | failures retain the hold and publish `failed`; a new configuration revision may recover without accepting the old generation |
| suspend/delete terminal effects | suspend removes the workload under its Service claim; deletion fences status revival and removes the canonical resources |

The normal model checks eight safety invariants. Eight realistic mutations
remove cross-owner exclusion, reverse checkpoint/settings ordering, accept stale
provision or readiness completion, duplicate a runtime start, clear the hold on
failure, revive after deletion, or steal an in-flight owner. Each mutation must
be rejected by its named invariant.

Run `verification/session_restart_coordination/verify.sh` from the repository
root. The script runs TLC 1.8.0, all mutations, and the focused Go race suites.
