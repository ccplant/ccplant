# Herdr RPC broker verification

This TLA+ model checks the concurrency boundary introduced by
`backend/pkg/provisioner/herdr_rpc_broker.go`. It exhaustively explores every
ordering of three calls, responses, cancellations, disconnects, and reconnects.

Run from the repository root:

```bash
verification/herdr_rpc_broker/verify.sh
```

The model proves within that scope that simultaneous calls have distinct wire
IDs, a response is delivered only to its originating HTTP call, cancellation
prevents later delivery, and a dead connection leaves no call waiting. The
script also checks broken variants and runs the linked Go regression tests.

It abstracts process startup timing, pipe buffering, JSON parsing, and OS-level
I/O failures. Those remain covered by Go tests and production observability,
not by this state model.
