---
name: verify-provisioner-server
description: Verify SM-07 provisioning claims, restart IDs, readiness and process exit ordering when changing the provisioner HTTP server or its lifecycle workers.
---

Run `verification/provisioner_server/verify.sh` from the repository root. It runs TLC 1.8.0 and the provisioner Go race tests. Read TLC results with the pstack /statechart skill.

The model covers one Server and up to three provisioning starts. Compare `Begin` with `claimProvisioning`, `handleRestartAgent`, and generation installation in `runProvision`. Compare `Start`, `Probe`, and `Ready` with process start, the AgentAPI Unix socket probe, and `publishAgentReady`. Compare `Exit` and `Report` with `recordAgentExit` and the close of `agentExited`. Compare `Stop` and `Stopped` with cancellation and channel/worker drain in `pauseAgent`.

A successful probe cannot publish ready after the process exit has been observed. A new start must wait for the previous generation's local status report to return. Two requests using the same active restart ID cannot launch concurrent workers. The model abstracts settings validation, OS exit detection latency, and asynchronous reporting over the network.

The unlock, drain, and early-ready variants must violate the named invariants. If a variant passes, inspect the corresponding action and regression test. Use `git log -- backend/pkg/provisioner/{server,restart,provision}.go` to find changes since the commit titled "Verify SM-07 provisioner server lifecycle". Refresh this record only after comparing changed synchronization and state updates with the model and running both checks.
