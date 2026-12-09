# Session runner lifecycle verification

This model verifies the durable runner lifecycle used to arbitrate allocation
claims and retirement. It explores every ordering for one runner and two
allocations across claim, acknowledge, runtime start, pre-start recovery,
recovered-runner fencing, retirement, and delayed registration.

Run from the repository root:

```sh
verification/session_runner_lifecycle/verify.sh
```

The model corresponds to:

- `Store.ClaimNext` and `Store.transitionLease` in `kv_store.go`;
- `Store.RetireRunner`, `Store.changeRunnerStatus`, and
  `Store.RequeueUnstarted` in `lifecycle.go`;
- missing-runner and stale-runner reconciliation in
  `session_pool_controller.go`.

The checked properties are that a runner owns at most one active allocation,
a draining runner owns and claims nothing, a retirement tombstone cannot be
reversed by delayed registration, and runner/allocation ownership states agree.

This is a bounded safety check. It does not prove progress during permanent
storage failures, behavior after the draining tombstone retention period,
Kubernetes Pod deletion, heartbeat delivery, or an unbounded number of
allocations. Requeue first removes the runner's allocation ownership. The
recovery-specific fence may then move the unowned runner from `claiming` or
`running` to the durable `draining` tombstone; it can never become reusable.
