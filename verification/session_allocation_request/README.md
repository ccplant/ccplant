# Session allocation request verification

This model verifies the claim and completion boundary implemented by
`KubernetesSessionManager` for local and external session allocation requests.

Run:

```bash
verification/session_allocation_request/verify.sh
```

The finite model explores two allocation requests and two allocator workers.
It checks every ordering of claim, assigned/error completion, and deletion. It
requires each request to have at most one claimer, requires assignment to carry
an allocated session ID, and prevents completion before a claim.

The model treats a successful Kubernetes Secret resource-version update as one
atomic step. It does not model permanent Kubernetes/API failure, notification
delivery, session creation inside the selected manager, or unbounded request
counts.
