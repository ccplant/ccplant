---
name: verify-auth-attempt
description: Verify Codex and Antigravity auth attempt terminal states, worker token binding, deadlines, and credential-save reservation. Use when changing either auth controller, codexauth.AttemptStore, or its persistence.
---

# Verify auth attempts

Run `verification/auth_attempt/verify.sh` from the repository root. It uses TLC 1.8.0 and Java 21 for both providers, checks six deliberately broken models, and runs the focused Go tests. Interpret TLC traces with the pstack /statechart skill. Run the catalog scenario `api.auth.attempt-state-machine` against the current PR preview and its dedicated Kubernetes Session Manager.

## Coverage

- `backend/internal/interfaces/controllers/codex_device_auth_controller.go` and `antigravity_auth_controller.go`. `authorizeWorker` validates the attempt-specific token before body processing. `mutateWorker` repeats the check on the record selected for update and rejects terminal, reserved, and expired attempts. Codex accepts a challenge only in starting, and Antigravity accepts subsequent challenges while waiting. Antigravity input uses the same state and deadline and does not affect status.
- `recordResult` first commits the exclusive reservation for an authorized result. Only the request that committed it proceeds to the separate credential write. Successful saves publish authorized and clear worker data. A credential-save error leaves the reservation in place because the storage response may be ambiguous. Launch failure, user cancellation, and polling-based expiry call `finishAttempt`, which leaves terminal records unchanged and cannot finish a reserved attempt.
- `backend/pkg/codexauth/types.go` and `backend/internal/infrastructure/repositories/kubernetes_codex_auth_attempt_repository.go`. `Mutate` applies a side-effect-free transition to the record read with its Kubernetes resourceVersion. A conflict retries from a fresh record. The fallback controller applies the transition under its attempt mutex. `Release` checks the owner and deletes the credential lock using object preconditions.
- `TerminalStable` preserves the first terminal outcome. `TokenBinding` prevents a callback from changing another attempt. `LiveAuthorization` checks that the deadline has not passed when the worker evaluates the reservation guard. `ExclusiveSave` requires that the credential write has an exclusive reservation and that the attempt is still nonterminal. The test runner requires counterexamples for removing the terminal, token, deadline, optimistic concurrency, reservation, and ambiguous save failure checks.

The model explores two attempts and two in-flight worker operations per provider. It separates guard evaluation, conditional commit, credential save, and status publication. It represents time as deadline crossing and token digests as symbolic attempt identities. The conditional commit compares the modeled record fields as a conservative abstraction of resourceVersion, which also detects writes that leave those fields unchanged. A conflict discards the old snapshot and allows the next read to apply the latest guards. Owner authentication, input contents, credential payload validation, credential lock lifecycle, and workload scheduling are outside the model. The model checks safety. A process crash or uncertain credential save or store failure during a reserved write may require operator reconciliation of that attempt.

If a trace depends on a modeled atomic action, compare it with the corresponding mutex or Kubernetes conditional write. If the trace follows legal product operations, add a regression against the code. Move the sync commit after checking changes to the tracked functions against the model.

The shared CodexGrant model also checks the provider and input payload alongside the request, owner, scope, attempt, Manager, and operation. Antigravity uses separate input submission and worker polling grants. The repository checks provider identity, matches the bound row on every retry, and compares the observed input version before saving. The Manager is selected before persistence and rechecked at dispatch and cleanup.

Sync commit: f401d60829332a6c05cad9d3d0482a7bf9d6aa6a
