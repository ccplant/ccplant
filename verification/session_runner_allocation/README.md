# Session runner allocation verification

This model verifies the generation and lease fencing used by the session runner
allocation lifecycle. It models two runners, two lease identities, and three
allocation generations. TLC explores every ordering of claim, acknowledge,
runtime start, failed lease, expired lease reclamation, and delayed unstarted
recovery within that bound.

Run from the repository root:

```sh
verification/session_runner_allocation/verify.sh
```

The model corresponds to:

- `Store.ClaimNext` and `Store.transitionLease` in `kv_store.go`;
- `Store.RequeueUnstarted` and `Store.MarkStarted` in `lifecycle.go`;
- the missing-runner recovery call in `session_pool_controller.go`.

The important property is that a delayed recovery captured for generation N
cannot requeue generation N+1, even if the new allocation has the same runner
ID. The generation argument on `RequeueUnstarted` is the implementation fence.

Replaying a lost response for the same runner registration before expiry
leaves the modeled state unchanged. After expiry, the same runner can use
`ReclaimExpired`, which advances the generation just as a different runner
would. The Go tests check registration identity and the unchanged deadline.

This is a bounded safety check. It does not prove liveness under permanent
storage failures, Kubernetes scheduling, notification delivery, cryptographic
token strength, or behavior for an unbounded number of allocations.
