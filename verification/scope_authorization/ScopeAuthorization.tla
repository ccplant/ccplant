---- MODULE ScopeAuthorization ----
EXTENDS TLC
CONSTANT Broken
VARIABLES teamLabel, userLabel, declaredTeam, tokenScope, legacyLabel, evidence

vars == <<teamLabel, userLabel, declaredTeam, tokenScope, legacyLabel, evidence>>
Scopes == {"user", "team"}
Init ==
    /\ teamLabel \in BOOLEAN
    /\ userLabel \in BOOLEAN
    /\ declaredTeam \in BOOLEAN
    /\ tokenScope \in Scopes \cup {"none"}
    /\ legacyLabel \in BOOLEAN
    /\ evidence \in SUBSET (Scopes \cup {"team-admin"})
Next == UNCHANGED vars
Spec == Init /\ [][Next]_vars

Targets ==
    IF teamLabel /\ userLabel /\ Broken = "creator-precedes-team" THEN {"user"}
    ELSE IF teamLabel THEN {"team"}
    ELSE IF declaredTeam /\ Broken # "missing-team-owner" THEN {}
    ELSE IF userLabel THEN {"user"}
    ELSE IF tokenScope \in Scopes THEN {tokenScope}
    ELSE IF legacyLabel THEN Scopes
    ELSE {}

Grants ==
    (evidence \cap Scopes) \cup (IF "team-admin" \in evidence THEN {"team"} ELSE {})

Allowed ==
    \/ \E scope \in Targets : scope \in Grants
    \/ Broken = "cross-domain" /\ Targets # {} /\ Grants # {}
    \/ Broken = "missing-target" /\ Targets = {}
    \/ Broken = "bypass" /\ Targets # {}

TeamOwnershipPrecedesCreator == teamLabel => Targets = {"team"}
TypedTokenIsolation ==
    (~teamLabel /\ ~userLabel /\ ~declaredTeam /\ tokenScope \in Scopes /\ Allowed) =>
        tokenScope \in Grants
ScopeEvidenceRequired == Allowed => \E scope \in Targets : scope \in Grants
MissingTeamOwnerDenied == declaredTeam /\ ~teamLabel => ~Allowed
====
