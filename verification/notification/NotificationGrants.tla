------------------------- MODULE NotificationGrants -------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES phase, request, owner, op, destination, revision, session, role, active, bad
vars == <<phase, request, owner, op, destination, revision, session, role, active, bad>>
Init ==
 /\ phase = "issued"
 /\ request = 1 /\ owner = "alice" /\ op = "send"
 /\ destination = "device" /\ revision = 1 /\ session = 1 /\ role = "admin" /\ active = TRUE /\ bad = FALSE
Match ==
 /\ (role = "admin" \/ Broken = "admin")
 /\ (session = 1 \/ Broken = "session")
 /\ (request = 1 \/ Broken = "request")
 /\ (owner = "alice" \/ Broken = "owner")
 /\ (op = "send" \/ Broken = "operation")
 /\ (destination = "device" \/ Broken = "destination")
 /\ (revision = 1 \/ Broken = "revision")
 /\ (active \/ Broken = "disabled")
Change ==
 /\ role' \in {role,"user"}
 /\ session' \in {session,2}
 /\ phase # "done"
 /\ request' \in {request,2} /\ owner' \in {owner,"bob"}
 /\ op' \in {op,"read"} /\ destination' \in {destination,"other"}
 /\ revision' \in {revision,2} /\ active' \in {active,FALSE}
 /\ UNCHANGED <<bad,phase>>
Commit ==
 /\ phase # "done"
 /\ phase' \in IF phase = "issued" THEN {"retry","done"} ELSE {"done"}
 /\ bad' = ((Match \/ (Broken = "retry" /\ phase = "retry")) /\
             (request # 1 \/ owner # "alice" \/ op # "send" \/ destination # "device" \/ revision # 1 \/ session # 1 \/ role # "admin" \/ ~active))
 /\ UNCHANGED <<request,owner,op,destination,revision, session, role, active>>
Spec == Init /\ [][Change \/ Commit]_vars
Authorized == ~bad
=============================================================================
