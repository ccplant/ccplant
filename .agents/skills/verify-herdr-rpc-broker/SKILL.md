---
name: verify-herdr-rpc-broker
description: Verify one-connection Herdr JSON-RPC multiplexing, ID ownership, cancellation, disconnect cleanup, and response routing when changing the provisioner Herdr RPC broker or handler.
---

Run `verification/herdr_rpc_broker/verify.sh` from the repository root. It runs
TLC 1.8.0 and the linked provisioner Go tests. Read every TLC result with the
pstack `/statechart` skill: use the shortest counterexample to explain failures
in code terms, and use its passing-state chart to review intended transitions.

The model covers `herdrRPCBroker.Call`, `startLocked`, `dispatchResponse`,
`stopLocked`, `Close`, and `Server.handleHerdrRPC` in
`backend/pkg/provisioner/{herdr_rpc_broker,server}.go`. `Call` models allocation
of a fresh internal wire ID and insertion into `pending`; `Respond` models ID
lookup, deletion, original-ID restoration, and channel delivery; `Cancel`
models request-context cancellation; `Disconnect` models failing every pending
call before reconnection.

The verified promises are: two waiting calls never own the same internal ID; a
response reaches only the HTTP call that originated it; a canceled call cannot
later receive a response; and a dead connection leaves no call waiting. The
model exhaustively checks every ordering for three calls and wire IDs. It
abstracts process startup timing, pipe capacity, JSON decoding, and kernel I/O.

The `reuse-client-id`, `strand-on-disconnect`, and `cancel-keeps-owner` variants
must violate `UniquePendingIDs`, `NoWaitingWhileDisconnected`, and
`CanceledCallsStayUndelivered`, respectively. If one passes, first compare the
corresponding model action with the covered Go critical section; do not weaken
an invariant to make it pass.

This record was synchronized with implementation commit `1cf4f2d` (`fix:
multiplex herdr rpc requests`). Before moving that commit forward, inspect
`git diff 1cf4f2d -- backend/pkg/provisioner/herdr_rpc_broker.go
backend/pkg/provisioner/server.go`, update the model for every changed atomic
step or ownership rule, run the complete verification including broken
variants, and confirm the model still describes the code.
