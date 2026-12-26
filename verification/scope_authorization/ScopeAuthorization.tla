---- MODULE ScopeAuthorization ----
EXTENDS TLC
CONSTANT Broken
VARIABLES teamLabel, userLabel, tokenScope, individualEvidence,
          teamEvidence, admin, legacyAllowed

vars == <<teamLabel, userLabel, tokenScope, individualEvidence,
          teamEvidence, admin, legacyAllowed>>
Init ==
    /\ teamLabel \in BOOLEAN
    /\ userLabel \in BOOLEAN
    /\ tokenScope \in {"individual", "team", "unresolved"}
    /\ individualEvidence \in BOOLEAN
    /\ teamEvidence \in BOOLEAN
    /\ admin \in BOOLEAN
    /\ legacyAllowed \in BOOLEAN

Next == UNCHANGED vars
Spec == Init /\ [][Next]_vars

ResolvedDomain ==
    IF userLabel /\ Broken = "creator-precedes-team" THEN "individual"
    ELSE IF teamLabel THEN "team"
    ELSE IF userLabel THEN "individual"
    ELSE tokenScope

TeamOwnershipPrecedesCreator == teamLabel => ResolvedDomain = "team"

ShadowAllowed ==
    CASE ResolvedDomain = "individual" -> individualEvidence \/ (Broken = "cross-domain" /\ teamEvidence)
      [] ResolvedDomain = "team" -> teamEvidence \/ admin
      [] OTHER -> Broken = "unresolved"

ScopeEvidenceRequired ==
    ShadowAllowed =>
      CASE ResolvedDomain = "individual" -> individualEvidence
        [] ResolvedDomain = "team" -> teamEvidence \/ admin
        [] OTHER -> FALSE

EnforcedAllowed == IF Broken = "enforce-shadow" THEN ShadowAllowed ELSE legacyAllowed
ShadowDoesNotEnforce == EnforcedAllowed = legacyAllowed
====
