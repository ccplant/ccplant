---
name: verify-resource-transfer
description: Verify atomic resource ownership transfer, dual source/target authorization, explicit KV transfer marking, stale-owner fencing, dry-run purity, and secret preservation. Use whenever changing resource_transfer, ResourceOwnershipTransferRepository, ownership labels, Kubernetes ownership transfer methods, or encrypted KV ownership checks.
---

# Verify resource ownership transfer

The user-facing promise is: a resource changes owner only when the actor can access both its current owner and its target owner, the change is explicitly marked as a transfer, and the same durable object and write-only secret data survive the transition.

Run from the repository root:

```bash
verification/resource_transfer/verify.sh
```

The script runs TLC 1.8.0 over `verification/resource_transfer/ResourceTransfer.tla`, then runs the Go race tests tied to the concrete use case, repositories, and encrypted KV boundary. Java, curl, mise, and network access for the first TLC download are required. The downloaded jar is cached outside the repository.

## Reading a result

- `Model checking completed. No error has been found.` means every reachable transition in the finite model satisfies every invariant.
- `BothOwnersAuthorized` failing means a transfer committed without authorization to its source or target owner.
- `OwnershipChangeIsExplicit` failing means an ownership change reached persistence without the explicit transfer marker required by encrypted KV storage.
- `ReplacementIsFenced` failing means a stale transfer overwrote a delete/create replacement.
- `SecretPreserved` failing means write-only data was cleared during transfer.
- `DryRunIsReadOnly`, `SingleCopy`, or `NoLossOnCommit` identify the corresponding mutation.
- A Go test failure identifies drift in the real use case, repository, or KV authorization code.

For a TLC failure, use `/statechart` to render the shortest counterexample in repository terms. Do not weaken an invariant to make a failure pass. Decide whether product code violates the promise or whether the model no longer describes the intended implementation.

## Code covered by the model

- `backend/internal/usecases/resource_transfer/transfer.go`: target authorization, source modification authorization, dry-run, and repository dispatch.
- `backend/internal/usecases/ports/repositories/resource_ownership.go`: ownership transfer contract.
- `backend/internal/infrastructure/repositories/kubernetes_session_profile_repository.go`: `TransferOwnership`, `saveProfile`, and `sessionProfileOwnershipChanged`.
- `backend/internal/infrastructure/repositories/kubernetes_webhook_repository.go`: `TransferOwnership`.
- `backend/internal/infrastructure/repositories/kubernetes_slackbot_repository.go`: `TransferOwnership`.
- `backend/internal/infrastructure/repositories/kubernetes_sandbox_policy_repository.go`: `TransferOwnership`.
- `backend/internal/infrastructure/kvstore/encrypted.go`: explicit marker and current/target owner authorization in `Update`.
- `backend/pkg/authzscope/context.go`: ownership-transfer context marker.

TLC treats each resource-version-checked persistence update as one atomic commit. It explores transfer, denial, dry-run, deletion/replacement races, and failure mutations for one source and one target owner. It does not prove identity hashing, Kubernetes or libSQL implementation correctness, HTTP authentication, more than one concurrent replacement, or confidentiality of process memory.

## Keeping the model synchronized

Last synchronized against commit `0ca604c1f3423169d008140776afb6a42c2bfaa5` plus the working-tree profile transfer fix that introduced `sessionProfileOwnershipChanged`.

When a covered function changes, compare its authorization checks, linearization point, marker propagation, and preservation behavior with the corresponding TLA+ action. Update the model and Go tests when behavior intentionally changes, rerun the verifier, and move this synchronization marker to the checked commit only after confirming the model still describes the code.

Before trusting changes to this skill, prove it can fail. The verifier runs broken variants that remove source authorization, target authorization, the explicit transfer marker, stale-owner fencing, dry-run purity, single-copy persistence, and secret preservation. Confirm each is rejected, then confirm the unmodified model and Go race tests pass.
