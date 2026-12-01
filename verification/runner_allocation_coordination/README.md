# XSM-01 runner allocation coordination

This model composes SM-01 allocation state with SM-02 runner state, including
the real cross-record boundaries rather than treating claim and acknowledge as
single atomic transitions.

Implementation mapping:

- `ReserveRunner`, `CommitClaim`, and `AbortReservation` map to
  `Store.ClaimNext` and its deferred rollback in `kv_store.go`.
- `Acknowledge` is the allocation CAS in `Store.transitionLease`;
  `FinishAcknowledge` is `changeRunnerStatusOrAlready` and explicitly models a
  failure between those writes followed by the same `(runner, lease)` retry.
- `RuntimeStarted` maps to `Store.MarkStarted` and runtime generation
  authorization in `session_runtime_controller.go`.
- `CaptureMissingRecovery` and `RequeueMissing` map to manager inventory
  reconciliation and `Store.RequeueUnstarted`, including its generation fence.
- `Retire` maps to the idle-only `Store.RetireRunner` tombstone transition.

Run `verification/runner_allocation_coordination/verify.sh`. It checks two
runners, two lease identities, and three generations, then proves the checker
rejects removal of acknowledge retry repair, lease identity validation, and
recovery generation fencing. The SM-02 verifier separately mutates the
idle-only runner claim CAS against the concrete store race test.

The bounded model covers safety and the availability of finite recovery steps;
it does not prove fairness, progress during permanent storage failure,
Kubernetes scheduling, or tombstone collection after retention.
