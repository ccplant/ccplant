--------------------------- MODULE MemoryGrant ---------------------------
EXTENDS Naturals
CONSTANT Mutation
Ops == {"save","search","read","update","delete"}
Writes == {"update","delete"}
VARIABLES grant, revision, accepted
vars == <<grant, revision, accepted>>
Init == /\ grant \in Ops
        /\ revision = 0
        /\ accepted = {}
ConcurrentWrite == /\ revision = 0
                   /\ revision' = 1
                   /\ UNCHANGED <<grant, accepted>>
Use == \E op \in Ops, request, scope, target, member \in BOOLEAN :
  /\ op = grant \/ Mutation = "operation"
  /\ request \/ Mutation = "request"
  /\ scope \/ Mutation = "scope"
  /\ target \/ Mutation = "target"
  /\ member \/ Mutation = "membership"
  /\ op \notin Writes \/ revision = 0 \/ Mutation = "cas"
  /\ accepted' = {<<op,request,scope,target,member,revision>>}
  /\ UNCHANGED <<grant,revision>>
Next == ConcurrentWrite \/ Use
Bound == \A a \in accepted :
    /\ a[1] = grant /\ a[2] /\ a[3] /\ a[4] /\ a[5]
    /\ a[1] \in Writes => a[6] = 0
=========================================================================
