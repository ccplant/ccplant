------------------------- MODULE ResourceTransfer -------------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES owner, exists, copies, inFlight, snapshotOwner, committed,
          commitLost, unauthorizedChanged, dryRunChanged, replacementCreated, secret,
          sourceAuthorized, targetAuthorized, transferMarked

vars == <<owner, exists, copies, inFlight, snapshotOwner, committed, commitLost,
          unauthorizedChanged, dryRunChanged, replacementCreated, secret,
          sourceAuthorized, targetAuthorized, transferMarked>>

Init ==
    /\ owner = "source"
    /\ exists = TRUE
    /\ copies = 1
    /\ inFlight = FALSE
    /\ snapshotOwner = "none"
    /\ committed = FALSE
    /\ commitLost = FALSE
    /\ unauthorizedChanged = FALSE
    /\ dryRunChanged = FALSE
    /\ replacementCreated = FALSE
    /\ secret = "preserved"
    /\ sourceAuthorized = TRUE
    /\ targetAuthorized = TRUE
    /\ transferMarked = FALSE

BeginAuthorizedTransfer ==
    /\ exists
    /\ owner = "source"
    /\ ~inFlight
    /\ sourceAuthorized
    /\ targetAuthorized
    /\ inFlight' = TRUE
    /\ snapshotOwner' = owner
    /\ transferMarked' = IF Broken = "ownership-marker" THEN FALSE ELSE TRUE
    /\ UNCHANGED <<owner, exists, copies, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, replacementCreated, secret, sourceAuthorized,
                   targetAuthorized>>

BeginUnauthorizedTargetTransfer ==
    /\ exists
    /\ owner = "source"
    /\ ~inFlight
    /\ sourceAuthorized' = TRUE
    /\ targetAuthorized' = FALSE
    /\ IF Broken = "target-authorization-guard"
          THEN /\ inFlight' = TRUE
               /\ snapshotOwner' = owner
               /\ transferMarked' = TRUE
          ELSE /\ inFlight' = inFlight
               /\ snapshotOwner' = snapshotOwner
               /\ transferMarked' = transferMarked
    /\ UNCHANGED <<owner, exists, copies, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, replacementCreated, secret>>

CommitTransfer ==
    /\ inFlight
    /\ (exists /\ owner = snapshotOwner) \/ Broken = "stale-owner-guard"
    /\ transferMarked \/ Broken = "ownership-marker"
    /\ owner' = "target"
    /\ exists' = IF Broken = "loss-on-commit" THEN FALSE ELSE TRUE
    /\ copies' = IF Broken = "duplicate-on-commit" THEN 2 ELSE 1
    /\ inFlight' = FALSE
    /\ committed' = TRUE
    /\ commitLost' = (Broken = "loss-on-commit")
    /\ secret' = IF Broken = "secret-loss" THEN "cleared" ELSE secret
    /\ UNCHANGED <<snapshotOwner, unauthorizedChanged, dryRunChanged,
                   replacementCreated, sourceAuthorized, targetAuthorized,
                   transferMarked>>

DryRun ==
    /\ exists
    /\ owner = "source"
    /\ IF Broken = "dry-run-write"
          THEN /\ owner' = "target"
               /\ dryRunChanged' = TRUE
          ELSE /\ owner' = owner
               /\ dryRunChanged' = FALSE
    /\ UNCHANGED <<exists, copies, inFlight, snapshotOwner, committed, commitLost,
                   unauthorizedChanged, replacementCreated, secret, sourceAuthorized,
                   targetAuthorized, transferMarked>>

UnauthorizedTransfer ==
    /\ exists
    /\ IF Broken = "authorization-guard"
          THEN /\ owner' = "target"
               /\ unauthorizedChanged' = TRUE
          ELSE /\ owner' = owner
               /\ unauthorizedChanged' = FALSE
    /\ UNCHANGED <<exists, copies, inFlight, snapshotOwner, committed, commitLost,
                   dryRunChanged, replacementCreated, secret, sourceAuthorized,
                   targetAuthorized, transferMarked>>

Delete ==
    /\ exists
    /\ exists' = FALSE
    /\ copies' = 0
    /\ owner' = "none"
    /\ UNCHANGED <<inFlight, snapshotOwner, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, replacementCreated, secret, sourceAuthorized,
                   targetAuthorized, transferMarked>>

CreateReplacement ==
    /\ ~exists
    /\ exists' = TRUE
    /\ copies' = 1
    /\ owner' = "replacement"
    /\ replacementCreated' = TRUE
    /\ secret' = "replacement"
    /\ UNCHANGED <<inFlight, snapshotOwner, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, sourceAuthorized, targetAuthorized, transferMarked>>

Next == BeginAuthorizedTransfer \/ BeginUnauthorizedTargetTransfer \/ CommitTransfer \/
        DryRun \/ UnauthorizedTransfer \/ Delete \/ CreateReplacement
Spec == Init /\ [][Next]_vars

KnownOwner == owner \in {"source", "target", "replacement", "none"}
SingleCopy == copies \in 0..1
NoLossOnCommit == ~commitLost
AuthorizationRequired == ~unauthorizedChanged
DryRunIsReadOnly == ~dryRunChanged
ReplacementIsFenced == replacementCreated => owner \in {"replacement", "none"}
SecretPreserved == (committed /\ ~replacementCreated) => secret = "preserved"
BothOwnersAuthorized == committed => (sourceAuthorized /\ targetAuthorized)
OwnershipChangeIsExplicit == committed => transferMarked
=============================================================================
