# SM-07 Provisioner server

Run `./verification/provisioner_server/verify.sh` from the repository root. TLC 1.8.0 generated 114 states, including 82 distinct states, to depth 13. The run checks one server through three starts. It abstracts settings validation, setup operations between phases, OS exit notification latency, and the asynchronous delivery of reports to the manager.

| Property | Deliberate mutation | Counterexample |
| --- | --- | --- |
| Exclusive | `unlock` | A second request starts a worker for the ID that still holds the provisioning slot. |
| CurrentGeneration | `drain` | The server accepts another generation before the old exit report completes. The old worker then publishes against the new generation. |
| ReadyProcess | `early-ready` | The socket probe succeeds, the process exits, and the worker publishes ready from the stale probe. |

The Go race tests exercise the real lifecycle guards. Removing the `processExited` check from `publishAgentReady` makes `TestExitedAgentCannotPublishReady` fail. `TestPauseRevokesReadyBeforeCancellationCompletes` holds the exit channel open and inspects the status while the old generation is draining.

The E2E scenario `api.session.provisioner-server-state-machine` runs the preview binary in an isolated Pod. It uses the Unix AgentAPI readiness protocol with a deterministic child process and checks the child PID and start history, duplicate restart requests, the stopping transition, unexpected exit, and retry.
