---- MODULE ProfileWriteGrant ----
EXTENDS Naturals
CONSTANT Broken
Targets == [id : 0..1, owner : 0..1, revision : 0..1, incarnation : 0..1]
Requests == 0..7
Operations == {"update", "delete", "read", "history"}
\* Requests 0 and 1 carry legacy session:create. Requests 2 and 3 carry
\* only new-format session:create. Request 4 is unauthenticated, and
\* request 5 has explicit session_profile:update. Requests 6 and 7 have
\* session_profile:read. Commit includes disclosing a row or history.
AllowsOperation(r, op) == (r < 2 /\ op \in {"update", "delete"}) \/ (r = 5 /\ op = "update")
                          \/ (r >= 6 /\ op \in {"read", "history"})
Actor(r) == IF r = 4 THEN 2 ELSE r % 2
NoGrant == [valid |-> FALSE, request |-> 4, operation |-> "update",
            target |-> [id |-> 0, owner |-> 0, revision |-> 0, incarnation |-> 0]]
VARIABLES record, request, operation, grant, unsafeCommit

vars == <<record, request, operation, grant, unsafeCommit>>
Init ==
    /\ record \in Targets
    /\ request \in Requests
    /\ operation \in Operations
    /\ grant = NoGrant
    /\ unsafeCommit = FALSE

Issue ==
    /\ ~grant.valid
    /\ Actor(request) = record.owner \/ Broken = "unauthenticated"
    /\ AllowsOperation(request, operation) \/ Broken \in {"unauthenticated", "missing-operation-permission"}
    /\ grant' = [valid |-> TRUE, request |-> request, operation |-> operation, target |-> record]
    /\ UNCHANGED <<record, request, operation, unsafeCommit>>

Interleave ==
    /\ record' \in Targets
    /\ request' \in Requests
    /\ operation' \in Operations
    /\ UNCHANGED <<grant, unsafeCommit>>

Commit ==
    /\ grant.valid
    /\ grant.request = request \/ Broken = "other-request"
    /\ grant.target = record \/ Broken = "stale-target"
    /\ grant.operation = operation \/ Broken = "other-operation"
    /\ unsafeCommit' = (Actor(request) # record.owner \/ ~AllowsOperation(request, operation) \/
                         grant.request # request \/ grant.operation # operation \/ grant.target # record)
    /\ grant' = NoGrant
    /\ UNCHANGED <<record, request, operation>>

Next == Issue \/ Interleave \/ Commit
Spec == Init /\ [][Next]_vars
CommitRequiresCurrentGrant == ~unsafeCommit
====
