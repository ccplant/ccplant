# XSM-04 provisioning lifecycle coordination

This model composes the session lifecycle (SM-04), persisted provision request
(SM-06), and provisioner worker lifecycle (SM-07). It follows a request from
exclusive claim through process readiness and session projection, then explores
suspend, process-exit reporting, replacement generation, retry, stale completion,
and terminal deletion.

Implementation correspondence:

- `backend/internal/infrastructure/services/provisioner_requests.go` owns the
  request claim, owner, request ID/generation, terminal projection, and
  replacement requeue guards.
- `backend/internal/infrastructure/services/kubernetes_session_manager.go` and
  `kubernetes_session_suspend.go` project request outcomes and coordinate
  suspend/resume with the durable session object.
- `backend/internal/infrastructure/services/kubernetes_session.go` fences
  deletion and timestamp-ordered session observations.
- `backend/pkg/provisioner/server.go`, `restart.go`, and `provision.go` serialize
  restart IDs, wait for the old process report, probe AgentAPI, and publish ready.

`verify.sh` checks the good model, five realistic mutations, and focused Go race
regressions at both sides of the manager/provisioner boundary.
