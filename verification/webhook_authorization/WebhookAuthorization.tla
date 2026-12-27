----------------------- MODULE WebhookAuthorization -----------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES rev, active, ticket, used, bad
vars == <<rev,active,ticket,used,bad>>
Init == /\ rev = 0 /\ active = TRUE /\ ticket = 2 /\ used = FALSE /\ bad = FALSE
Check(name, valid) == (Broken = name) \/ valid
Acquire ==
 /\ ticket = 2 /\ active
 /\ ticket' = rev
 /\ UNCHANGED <<rev,active,used,bad>>
Change ==
 /\ rev = 0 /\ rev' = 1
 /\ UNCHANGED <<active,ticket,used,bad>>
Pause ==
 /\ active /\ active' = FALSE
 /\ UNCHANGED <<rev,ticket,used,bad>>
Commit ==
 /\ ticket # 2
 /\ Check("revision",ticket = rev)
 /\ Check("active",active)
 /\ Check("replay",~used)
 /\ used' = TRUE
 /\ UNCHANGED <<rev,active,ticket>>
 /\ \E sameOwner,operation,request,signed,target \in BOOLEAN :
     /\ Check("scope",sameOwner)
     /\ Check("op",operation)
     /\ Check("request",request)
     /\ Check("signature",signed)
     /\ Check("destination",target)
     /\ bad' = (bad \/ ~(sameOwner /\ operation /\ request /\ signed /\ target /\ active /\ ticket = rev /\ ~used))
Next == Acquire \/ Change \/ Pause \/ Commit
Safe == ~bad
=============================================================================
