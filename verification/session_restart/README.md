# SM-24 Session restart/checkpoint/apply lifecycle

This model extracts the parent configuration phase, manager Service annotation
ownership, checkpoint, settings application, and runtime readiness ordering.

| Model transition or guard | Implementation evidence |
|---|---|
| `Begin` admits only terminal phases and records one owner | `changeSessionRuntime` CAS-saves `waiting_idle`; `setRestartPhase` stores `restart-request` |
| `Pause` admits a busy runtime only for force policy | `waitRestartIdle` skips cooperative cancellation only for `busy_policy=force`; `PauseSession` then waits for process exit |
| `Pause` precedes `Checkpoint` | `pauseSession` sets the hold, calls provisioner `/pause`, then `checkpointSessionState` |
| `Apply` follows the checkpoint | `PrepareSessionResume` persists the complete settings after checkpointing |
| `Resume` starts one owned generation | `RestartSession` uses the request ID and `waitOwnedRestart` joins same-owner retries |
| `Publish` requires runtime readiness | `waitRestartReady` matches both `ready` and `restart_id` before `finishRestart` clears the hold |
| `Fail` retains the hold | failure paths set phase `failed`; automatic resume remains fenced by the hold annotation |
| recovery | terminal `failed` admits a new request; stale owners cannot advance the new request |

The model includes controller phases `ready`, `waiting_idle`, `pausing`,
`restarting`, `paused`, and `failed`, plus manager phases `process_paused` and
`resuming`. It also models a busy turn and distinguishes force from cooperative
idle waiting. It checks seven implementation-shaped mutations: duplicate start for
the same owner, settings before checkpoint, early ready publication, clearing
the hold on failure, ownership theft, stale retry join, and implementing force as
cooperative cancellation.

TLC explores 301 states (101 distinct) to depth 12 for the normal model.

Run `verification/session_restart/verify.sh` from the repository root.
