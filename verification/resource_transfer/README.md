# SM-25 Resource ownership transfer

`ResourceTransfer.tla` models the persisted ownership transition
`source -> transfer in-flight -> target`, plus dry-run, authorization denial,
delete/create replacement, and failure before the atomic commit.

Implementation correspondence:

- `resource_transfer.UseCase.Transfer` validates the actor, target scope, and
  source ownership before `BeginAuthorizedTransfer`;
- each Kubernetes repository's `TransferOwnership` performs
  `CommitTransfer`, comparing persisted ownership and updating with the same
  Secret or ConfigMap `resourceVersion`;
- the repository update is the linearization point: a conflict leaves the
  source or newer replacement unchanged, so retry starts from a fresh read;
- dry-run returns before persistence; non-ownership data is copied from the
  current object and Secret data keys are retained.

The checked invariants cover one durable copy, no committed ownership loss,
authorization of both the current and target owners, an explicit ownership
transfer marker, dry-run guards, replacement generation fencing, known ownership
states, and write-only secret preservation. The verifier requires counterexamples
for realistic mutations removing the stale-owner guard, either authorization
guard, the explicit transfer marker, or the dry-run guard, and mutations causing
loss, duplicate copies, or secret loss during commit.

Run `verification/resource_transfer/verify.sh` from the repository root.
