---- MODULE ProfileWriteGrant ----
EXTENDS Naturals
CONSTANT Broken
Targets == [id : 0..1, owner : 0..1, revision : 0..1, incarnation : 0..1]
Requests == 0..4
Actor(r) == IF r = 4 THEN 2 ELSE r % 2
NoGrant == [valid |-> FALSE, request |-> 4,
            target |-> [id |-> 0, owner |-> 0, revision |-> 0, incarnation |-> 0]]
VARIABLES record, request, grant, unsafeCommit

vars == <<record, request, grant, unsafeCommit>>
Init ==
    /\ record \in Targets
    /\ request \in Requests
    /\ grant = NoGrant
    /\ unsafeCommit = FALSE

Issue ==
    /\ ~grant.valid
    /\ Actor(request) = record.owner \/ Broken = "unauthenticated"
    /\ grant' = [valid |-> TRUE, request |-> request, target |-> record]
    /\ UNCHANGED <<record, request, unsafeCommit>>

Interleave ==
    /\ record' \in Targets
    /\ request' \in Requests
    /\ UNCHANGED <<grant, unsafeCommit>>

Commit ==
    /\ grant.valid
    /\ grant.request = request \/ Broken = "other-request"
    /\ grant.target = record \/ Broken = "stale-target"
    /\ unsafeCommit' = (Actor(request) # record.owner \/ grant.request # request \/ grant.target # record)
    /\ grant' = NoGrant
    /\ UNCHANGED <<record, request>>

Next == Issue \/ Interleave \/ Commit
Spec == Init /\ [][Next]_vars
CommitRequiresCurrentGrant == ~unsafeCommit
====
