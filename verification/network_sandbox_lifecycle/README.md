# Network sandbox lifecycle

This model covers the ordering boundary between network-filter startup, concrete
policy application, user-controlled process startup, and publication of session
readiness. It maps to `runProvision`, `configureNetworkFilterPolicy`,
`buildSandboxContainers`, and `resolveSandboxParams`.

The checked invariants require every user-controlled process and ready session
to have the current policy enforced, and prevent policy failures from continuing
to process startup. Four mutations prove detection of the former deferred
passthrough window, stale policy application, ignored control-plane failure, and
early readiness.

Run `verification/network_sandbox_lifecycle/verify.sh` from the repository root.
The runner checks the valid model, rejects all four mutations, and executes the
linked Go regressions.
