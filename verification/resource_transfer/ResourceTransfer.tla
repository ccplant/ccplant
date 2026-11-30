------------------------- MODULE ResourceTransfer -------------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES owner, exists, copies, inFlight, snapshotOwner, committed,
          commitLost, unauthorizedChanged, dryRunChanged, replacementCreated, secret

vars == <<owner, exists, copies, inFlight, snapshotOwner, committed, commitLost,
          unauthorizedChanged, dryRunChanged, replacementCreated, secret>>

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

BeginAuthorizedTransfer ==
    /\ exists
    /\ owner = "source"
    /\ ~inFlight
    /\ inFlight' = TRUE
    /\ snapshotOwner' = owner
    /\ UNCHANGED <<owner, exists, copies, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, replacementCreated, secret>>

CommitTransfer ==
    /\ inFlight
    /\ (exists /\ owner = snapshotOwner) \/ Broken = "stale-owner-guard"
    /\ owner' = "target"
    /\ exists' = IF Broken = "loss-on-commit" THEN FALSE ELSE TRUE
    /\ copies' = IF Broken = "duplicate-on-commit" THEN 2 ELSE 1
    /\ inFlight' = FALSE
    /\ committed' = TRUE
    /\ commitLost' = (Broken = "loss-on-commit")
    /\ secret' = IF Broken = "secret-loss" THEN "cleared" ELSE secret
    /\ UNCHANGED <<snapshotOwner, unauthorizedChanged, dryRunChanged,
                   replacementCreated>>

DryRun ==
    /\ exists
    /\ owner = "source"
    /\ IF Broken = "dry-run-write"
          THEN /\ owner' = "target"
               /\ dryRunChanged' = TRUE
          ELSE /\ owner' = owner
               /\ dryRunChanged' = FALSE
    /\ UNCHANGED <<exists, copies, inFlight, snapshotOwner, committed, commitLost,
                   unauthorizedChanged, replacementCreated, secret>>

UnauthorizedTransfer ==
    /\ exists
    /\ IF Broken = "authorization-guard"
          THEN /\ owner' = "target"
               /\ unauthorizedChanged' = TRUE
          ELSE /\ owner' = owner
               /\ unauthorizedChanged' = FALSE
    /\ UNCHANGED <<exists, copies, inFlight, snapshotOwner, committed, commitLost,
                   dryRunChanged, replacementCreated, secret>>

Delete ==
    /\ exists
    /\ exists' = FALSE
    /\ copies' = 0
    /\ owner' = "none"
    /\ UNCHANGED <<inFlight, snapshotOwner, committed, commitLost, unauthorizedChanged,
                   dryRunChanged, replacementCreated, secret>>

CreateReplacement ==
    /\ ~exists
    /\ exists' = TRUE
    /\ copies' = 1
    /\ owner' = "replacement"
    /\ replacementCreated' = TRUE
    /\ secret' = "replacement"
    /\ UNCHANGED <<inFlight, snapshotOwner, committed, commitLost, unauthorizedChanged,
                   dryRunChanged>>

Next == BeginAuthorizedTransfer \/ CommitTransfer \/ DryRun \/
        UnauthorizedTransfer \/ Delete \/ CreateReplacement
Spec == Init /\ [][Next]_vars

KnownOwner == owner \in {"source", "target", "replacement", "none"}
SingleCopy == copies \in 0..1
NoLossOnCommit == ~commitLost
AuthorizationRequired == ~unauthorizedChanged
DryRunIsReadOnly == ~dryRunChanged
ReplacementIsFenced == replacementCreated => owner \in {"replacement", "none"}
SecretPreserved == (committed /\ ~replacementCreated) => secret = "preserved"
=============================================================================
