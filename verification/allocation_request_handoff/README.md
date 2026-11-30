# XSM-02 Allocation Request Handoff

This composite model covers the boundary from an exclusively claimed SM-03
request to creation of exactly one SM-01 runner allocation. The request claim
owner and generation fence target creation; the request becomes assigned only
after the target exists. Creation failure terminates the request as error, and
retry advances the request generation only after the partial pending target is
version-checked and removed. A target already leased by a runner is never
removed by delayed rollback.

Implementation correspondence:

- request claim/terminal guards: `session_allocator.go` and
  `sessionallocation/worker.go`;
- target creation and duplicate create rejection: `Server.createPoolSession`
  and `sessionrunner.Store.Enqueue`;
- generation/status/version guarded failure rollback:
  `sessionrunner.Store.DeletePendingAllocation`;
- target claim generation and ownership: `sessionrunner.Store.ClaimNext`.

Run `verification/allocation_request_handoff/verify.sh`. The script checks the
normal model, five realistic mutations, and the focused Go regressions.
