---
name: verify-native-session
description: Verify Native Session Manager process startup, durable teardown, Unix socket routing, and restart recovery. Use when changing NativeSessionManager, the native agent start lock, or the native runtime transport.
---

# Verify Native session

Run `verification/native_session/verify.sh` from the repository root. The runner uses TLC 1.8.0 and Java 21, checks the expected counterexamples, and runs race-enabled Go regressions using Go 1.26.11. Use the pstack `/statechart` skill to read the result and counterexample traces.

| Property | User-visible effect | Implementation |
| --- | --- | --- |
| `NoLateStart` | A delayed allocation or a provisioner that already holds a claim cannot start a deleted session. | `CreateSessionDirect` serializes PID commitment and publication with `DeleteSession`. The manager retains a deleted-ID marker. `nativeexecution.Start` holds the same file lock as the termination write while it checks state and calls `exec.Cmd.Start`. |
| `DurableDelete` | A daemon crash during cleanup cannot lose the termination decision. | `DeleteSession` writes `terminating` under the start lock, removes the in-memory provision request and records the deleted ID before signaling the group. `restoreSessions` can complete marker creation from an interrupted termination write sequence. |
| `RouteFenced` | A new proxy request stops reaching the native agent once termination starts. | `NativeSession.Addr` gates dispatch on `running`. `sessionmanager.Handlers.ProxySession` uses the native Unix transport. `restoreSessions` publishes only an eligible running session with a healthy runtime. |
| `Finalized`, `CleanupConverges` | Deletion removes the process group, session state and runtime route, including after daemon restart. | Native agents inherit the provisioner's group. `terminateNativeProcessGroup` waits for the group before removing files. `restoreSessions` checks process identity and treats a surviving group member as sufficient identity for teardown. |

The model covers one native runner ID, one provisioner claim and one agent process group. `Create` represents what other goroutines can observe after the manager mutex is released. The model treats provisioning reports before ready as part of `creating`. `Claim` is separate because a claim made before deletion can reach the agent start lock after deletion. Reap, state removal, and process restart are separate events. The restart action abstracts the completed startup scan and cleanup. Convergence assumes successful process termination and filesystem cleanup after a fair retry or a daemon restart. Proxy admission is the address read. Requests already admitted can be in flight during cleanup.

The bounds assume a single daemon per state directory, a functioning local filesystem, and workloads in the managed process group. The model excludes power loss, daemon failure before initial PID persistence, independently detached processes, legacy agents started in a different process group, health-probe delay after unexpected exit, and parent route reconciliation. The dedicated E2E `api.session.native-state-machine` runs a Native Session Manager and the real provisioner, checks its HMAC-authenticated proxy, and interrupts deletion while the group is still alive. See `e2e/README.md` for the Linux execution contract.

The runner checks early publication, delayed create, missing agent start fence, volatile deletion, a separate agent process group, restoration of terminal state and an open terminating route. For an implementation mutation, temporarily allow `terminating` in the switch in `nativeexecution.Start`, or use a Go source overlay. `cd backend && mise x go@1.26.11 -- go test ./pkg/nativeexecution -run TestNativeStartRequiresOutstandingProvision -count=1` must fail the `terminating` subtest. Restore the guard and rerun the verifier.

## Linux UID leases

`NativeSlots.tla` checks safety separately from the process-group lifecycle. Two fixed UID slots and three single-use lease identities allow concurrent tenants, pool exhaustion and a replacement while another tenant remains active. The root-owned helper selects a free slot by exclusive cgroup v2 directory creation. No free slot means no reservation. The manager commits a prepared lease over its private channel. Disconnect before or after commit starts draining.

- `Exclusive` rejects sharing a UID even during preparation or teardown (`share-uid`).
- `ReservedUntilClean` requires the directory to survive disconnect and ambiguous cleanup (`early-release`, `forget-failure`). Successful drain combines killing descendants, confirming populated=0 and removing the directory. Failed drain quarantines the slot until a successful retry.
- `RestartFenced` rejects restoring live leases (`restore-live`). Restart combines manager channel loss and helper startup reconciliation. Admission resumes only after all residual directories drain. A failed recovery may block indefinitely.
- `CurrentLeaseOnly` checks stop requests against lease identity. The `uid-only` counterexample requires successful cleanup, reuse and a delayed request from the previous lease.

The model assumes a trusted manager, one authenticated helper with fixed policy, distinct lease channels, cgroup confinement from birth and fresh namespaces whose private writable state disappears with the last descendant. It abstracts commit as launch and restart as a global fence. It does not verify kernel isolation, channel authentication, in-flight protocol timing, persistent storage cleanup, macOS or eventual recovery. Check these assumptions against the implementation and host tests.

## Synchronization

Last synchronized against implementation commit `3f727965df1eaad595ede5a494dcbb608006a345`. Compare the transitions with the implementation and rerun the verifier before advancing the synchronization commit.
