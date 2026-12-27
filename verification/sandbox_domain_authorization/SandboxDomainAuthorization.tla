---- MODULE SandboxDomainAuthorization ----
CONSTANT Broken
Operations == {"read-session", "read-policy", "replace-ignored", "delete-policy", "transfer-policy"}
LegacyPermissions == {"session:read", "session:create"}
Targets == [id : {0, 1}, owner : {0, 1}, generation : {0, 1}, revision : {0, 1}]

VARIABLES operation, legacy, explicit, oldVersion, admin, request, usedRequest,
          issuedTarget, usedTarget, usedOperation

LegacyPermission(op) == IF op \in {"replace-ignored", "delete-policy", "transfer-policy"} THEN "session:create" ELSE "session:read"

RestoredPermissions ==
    IF oldVersion
    THEN IF Broken = "legacy" THEN explicit ELSE {op \in Operations : admin \/ LegacyPermission(op) \in legacy}
    ELSE explicit

CanIssue == operation \in RestoredPermissions

Matches ==
    /\ CanIssue
    /\ (Broken = "operation" \/ operation = usedOperation)
    /\ (Broken = "request" \/ request = usedRequest)
    /\ (Broken = "target" \/ issuedTarget = usedTarget)

Init ==
    /\ operation \in Operations
    /\ usedOperation \in Operations
    /\ legacy \in SUBSET LegacyPermissions
    /\ explicit \in SUBSET Operations
    /\ oldVersion \in BOOLEAN
    /\ admin \in BOOLEAN
    /\ request = 0
    /\ usedRequest \in {0, 1}
    /\ issuedTarget = [id |-> 0, owner |-> 0, generation |-> 0, revision |-> 0]
    /\ usedTarget \in Targets

Stutter == UNCHANGED <<operation, legacy, explicit, oldVersion, admin, request, usedRequest,
                       issuedTarget, usedTarget, usedOperation>>

LegacyPreserved == oldVersion => (CanIssue <=> (admin \/ LegacyPermission(operation) \in legacy))
NewRequiresExplicitPermission == ~oldVersion => (CanIssue <=> operation \in explicit)
GrantBoundToOperation == Matches => operation = usedOperation
GrantBoundToRequest == Matches => request = usedRequest
GrantBoundToTarget == Matches =>
    /\ issuedTarget.id = usedTarget.id
    /\ issuedTarget.owner = usedTarget.owner
    /\ issuedTarget.generation = usedTarget.generation
    /\ issuedTarget.revision = usedTarget.revision

====
