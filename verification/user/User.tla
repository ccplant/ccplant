------------------------------- MODULE User -------------------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES status, actor, restorePrepared, accepted, acceptedFrom,
          restored, restoredFrom, restoredBy, everInactive

vars == <<status, actor, restorePrepared, accepted, acceptedFrom,
          restored, restoredFrom, restoredBy, everInactive>>

Init ==
    /\ status = "active"
    /\ actor = "admin"
    /\ restorePrepared = FALSE
    /\ accepted = FALSE
    /\ acceptedFrom = "none"
    /\ restored = FALSE
    /\ restoredFrom = "none"
    /\ restoredBy = "none"
    /\ everInactive = FALSE

ChooseActor ==
    /\ actor' \in {"admin", "user"}
    /\ UNCHANGED <<status, restorePrepared, accepted, acceptedFrom,
                   restored, restoredFrom, restoredBy, everInactive>>

Authenticate ==
    /\ ~accepted
    /\ status = "active" \/ Broken = "auth-guard"
    /\ accepted' = TRUE
    /\ acceptedFrom' = status
    /\ UNCHANGED <<status, actor, restorePrepared, restored, restoredFrom,
                   restoredBy, everInactive>>

Suspend ==
    /\ status = "active"
    /\ actor = "admin"
    /\ status' = "suspended"
    /\ UNCHANGED <<actor, restorePrepared, accepted, acceptedFrom, restored,
                   restoredFrom, restoredBy, everInactive>>

PrepareRestore ==
    /\ status = "suspended"
    /\ actor = "admin" \/ Broken = "restore-role"
    /\ restorePrepared' = TRUE
    /\ restoredFrom' = IF Broken = "restore-source" THEN "inactive" ELSE status
    /\ restoredBy' = actor
    /\ UNCHANGED <<status, actor, accepted, acceptedFrom, restored, everInactive>>

Deactivate ==
    /\ status \in {"active", "suspended"}
    /\ status' = "inactive"
    /\ everInactive' = TRUE
    /\ UNCHANGED <<actor, restorePrepared, accepted, acceptedFrom, restored,
                   restoredFrom, restoredBy>>

CommitRestore ==
    /\ restorePrepared
    /\ status = "suspended" \/ Broken = "stale-fence"
    /\ restoredFrom = "suspended" \/ Broken = "restore-source"
    /\ actor = restoredBy
    /\ actor = "admin" \/ Broken = "restore-role"
    /\ status' = "active"
    /\ restorePrepared' = FALSE
    /\ restored' = TRUE
    /\ UNCHANGED <<actor, accepted, acceptedFrom, restoredFrom, restoredBy,
                   everInactive>>

Next == ChooseActor \/ Authenticate \/ Suspend \/ PrepareRestore \/
        Deactivate \/ CommitRestore
Spec == Init /\ [][Next]_vars

KnownStatus == status \in {"active", "inactive", "suspended"}
OnlyActiveAuthenticates == accepted => acceptedFrom = "active"
RestoreAuthorization == restored => restoredBy = "admin"
RestoreSource == restored => restoredFrom = "suspended"
InactiveIsTerminal == everInactive => status = "inactive"
=============================================================================
