---
name: verify-session-profile-versioning
description: Verify bounded Session Profile revision retention, monotonic version numbers, rollback-as-new-version behavior, and ownership-boundary history removal. Use whenever changing SessionProfile version fields, version history persistence, rollback, historical profile selection, or ownership transfer of versioned profiles.
---

# Verify Session Profile versioning

The user-facing promise is: the current Session Profile and its three immediately preceding revisions remain selectable, rollback copies a retained revision into a new monotonically increasing version, and ownership transfer cannot expose restorable history from the previous owner.

Run from the repository root:

```bash
verification/session_profile_versioning/verify.sh
```

The script runs TLC 1.8.0 over every update and rollback sequence in a finite three-content model, confirms deliberately broken retention and rollback models fail, then runs the repository tests against the Kubernetes-shaped persistence implementation. Java, curl, mise, and network access for the first TLC download are required; the jar is cached outside the repository.

## Reading a result

- `Model checking completed. No error has been found.` means all reachable modeled sequences keep at most three prior revisions, keep contiguous monotonically increasing version numbers, and restore the selected content.
- `HistoryWithinLimit` failing means more than three previous revisions remained selectable.
- `HistoryIsContiguous` failing means an update or rollback reused or skipped a version number.
- `RollbackRestoresSelectedContent` failing means rollback created a new revision without copying the selected revision.
- A Go test failure identifies drift in retention, rollback, or ownership-boundary behavior in the real repository.

For a TLC failure, use `/statechart` to render the shortest counterexample in repository terms. Do not weaken an invariant to make a failure pass. Decide whether the implementation violates the promise or the model no longer describes the intended product behavior.

## Code covered by the model

- `backend/internal/domain/entities/session_profile.go`: profile version identity.
- `backend/internal/infrastructure/repositories/kubernetes_session_profile_repository.go`: `buildVersionedProfileSecret`, `GetVersion`, `ListVersions`, `Rollback`, and `TransferOwnership` history removal.
- `backend/internal/interfaces/controllers/session_profile_controller.go`: version list and rollback API response redaction.
- `backend/internal/interfaces/controllers/session_controller.go`: explicit historical revision selection at launch.

TLC treats each repository update or rollback as atomic and models arbitrary repeated updates and rollbacks over three distinguishable contents. The concrete libSQL path additionally relies on its existing graph-wide CAS. This check does not prove encryption, HTTP authorization, profile-source graph resolution, or Kubernetes availability; those remain covered by the secret-confidentiality, resource-transfer, and session-secret-authorization verifiers.

## Keeping the model synchronized

Last synchronized against implementation commit `7c2ae21` on 2026-12-14 after confirming the model still describes that commit.

When covered code changes, compare its atomic step, history ordering, retention count, version increment, selected rollback content, and ownership-boundary behavior with the TLA+ actions. Update the model and tests when behavior intentionally changes, rerun the verifier, and move the synchronization marker only after both TLC and the real-code tests pass.

Before trusting changes to this skill, prove it can fail: on a scratch change, increase `retainedSessionProfileVersions` or stop copying the selected rollback content, run the command and retain the failing Go test, revert only that scratch change, and rerun until the broken models fail and the good model plus Go tests pass.

## Typed profile update grants

Run `verification/profile_write_grant/verify.sh` when changing authenticated request snapshots, profile update grants, or the repository update boundary. The model allows ownership, revision, incarnation and request to change between grant issuance and commit. It rejects forged issuance, missing operation permissions, cross-operation and cross-request use, and stale-target commits. Legacy token compatibility is represented by requests with inherited profile permissions.

The implementation binds the grant in `backend/pkg/auth/profile_write_grant.go` and checks it against the submitted profile and the stored row in `backend/internal/infrastructure/repositories/kubernetes_session_profile_repository.go`. The concrete write uses the resource version, with an additional graph-wide CAS for the SQL-backed profile repository. The model assumes scope evidence authenticated for the request and an atomic recheck/commit. It does not check membership-provider changes during an already authenticated request. The model illustrates the shared grant binding through update and delete. Go tests exercise token restoration and the additional concrete create, rollback, copy, transfer, and Settings Secret detach grants.

The grant check was added on top of `2f054c394a2a648921fbeaec389c9bbbd77edadc` in the same patch as the new model.
