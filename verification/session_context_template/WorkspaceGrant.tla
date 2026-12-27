--------------------------- MODULE WorkspaceGrant ---------------------------
CONSTANT Broken
VARIABLES presented, committed
vars == <<presented, committed>>

\* A single issued grant represents an authenticated request with a
\* workspace permission and scope check. Each field has an alternative.
Issued == [request |-> 0, operation |-> 0, target |-> 0, status |-> 0, generation |-> 0, scope |-> 0, version |-> 0, destination |-> 0]
Candidates == [request: {0, 1}, operation: {0, 1}, target: {0, 1},
               status: {0, 1}, generation: {0, 1}, scope: {0, 1}, version: {0, 1}, destination: {0, 1}]

Init == /\ presented = Issued
        /\ committed = FALSE

Present ==
    /\ ~committed
    /\ presented' \in Candidates
    /\ UNCHANGED committed

Commit ==
    /\ ~committed
    /\ \A field \in DOMAIN Issued :
        presented[field] = Issued[field] \/ Broken = field
    /\ committed' = TRUE
    /\ UNCHANGED presented

Next == Present \/ Commit
Spec == Init /\ [][Next]_vars
GrantBinding == committed => presented = Issued
=============================================================================
