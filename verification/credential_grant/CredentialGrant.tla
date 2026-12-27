---- MODULE CredentialGrant ----
EXTENDS Naturals
CONSTANT Broken
Targets == [owner : 0..1, revision : 0..1]
Requests == 0..7
Operations == {"write", "delete", "use", "read", "list"}
\* Requests 0 and 1 carry legacy session:create. Requests 2 and 3 carry
\* only new-format session:create. Request 4 is unauthenticated, and
\* request 5 has explicit credentials:write. Requests 6 and 7 carry legacy session:read.
AllowsOperation(r, op) == (r >= 6 /\ op \in {"read", "list"}) \/ (r < 2 /\ op \in {"write", "delete", "use"}) \/ (r = 5 /\ op = "write")
Actor(r) == IF r = 4 THEN 2 ELSE r % 2
NoGrant == [valid |-> FALSE, request |-> 4, operation |-> "write",
            target |-> [owner |-> 0, revision |-> 0]]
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
