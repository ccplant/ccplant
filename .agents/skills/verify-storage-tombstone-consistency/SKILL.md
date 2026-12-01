---
name: verify-storage-tombstone-consistency
description: Verify composed SM-12 storage lifecycle and SM-20 file tombstone fencing, reconciliation, retry, and replacement/ABA behavior. Use when changing storage attachment, file manifests, storage deletion, Kubernetes storage persistence, or provisioner storage sync.
---

# Verify Storage Tombstone Consistency

Read `verification/storage_tombstone_consistency/README.md`, then map the change
to its implementation boundary before running checks.

Run:

1. `verification/storage_tombstone_consistency/verify.sh` and require the good
   model plus every declared mutation result.
2. From `backend/`, run race-enabled tests for the changed storage entity,
   controller, repository, attachment resolver, and provisioner sync packages.
3. Run the repository lint and test targets before push.
4. For a PR preview, run catalog scenario
   `api.integration.storage-tombstone-consistency`; it must observe ready-only
   attachment, revisioned file create/update/delete, dirty-local tombstone
   convergence, retry after a failed pull, storage deletion fencing, and no
   resurrection.

Treat a cursor advance after an unapplied remote change, acceptance of a stale
ConfigMap resourceVersion, or reuse of a deleted storage identity as a failure.
Record TLC generated/distinct states, invariant names, mutations, race tests,
preview image digest, scenario duration, and cleanup evidence in XSM-07.
