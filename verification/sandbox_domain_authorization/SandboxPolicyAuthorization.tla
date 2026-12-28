---- MODULE SandboxPolicyAuthorization ----
CONSTANT Fence
Ops == {"list","read","create","update","assign"}
Reads == {"list","read"}
VARIABLES op, old, sessionRead, sessionCreate, explicit, owner, member, team, used
vars == <<op,old,sessionRead,sessionCreate,explicit,owner,member,team,used>>
Init ==
    /\ op \in Ops
    /\ old \in BOOLEAN
    /\ sessionRead \in BOOLEAN
    /\ sessionCreate \in BOOLEAN
    /\ explicit \in BOOLEAN
    /\ owner \in BOOLEAN
    /\ member \in BOOLEAN
    /\ team \in BOOLEAN
    /\ used \in [operation: Ops, request:{0,1}, target:{0,1}, scope:{0,1}, generation:{0,1}, revision:{0,1}]
Stutter == UNCHANGED vars
Legacy == IF op \in Reads THEN sessionRead ELSE sessionCreate
Permission == IF old THEN Legacy ELSE explicit
ScopeOK == IF team THEN member ELSE owner
Issued == [operation |-> op, request |-> 0, target |-> 0, scope |-> 0, generation |-> 0, revision |-> 0]
Commit == Permission /\ ScopeOK /\ ( ~Fence \/ used = Issued )
Binding == Commit => used = Issued
Preservation == (used = Issued) =>
 (Commit <=> (((team /\ member) \/ (~team /\ owner)) /\
   ((~old /\ explicit) \/ (old /\ ((sessionRead /\ op \in Reads) \/
       (sessionCreate /\ op \in {"create","update","assign"}))))))
====
