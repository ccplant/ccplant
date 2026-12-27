--------------------------- MODULE SystemSettings ---------------------------
EXTENDS Naturals
CONSTANT Mutation
AdminOps == {"read","history","update"}
Ops == AdminOps \cup {"base","defaults","url"}
Allowed == [s \in {"api","manager","notification","worker"} |->
 CASE s="api" -> {"base"} [] s="manager" -> {"base","defaults"}
 [] s="notification" -> {"url"} [] OTHER -> {}]
VARIABLES grant, revision, accepted
Init == /\ grant \in Ops
        /\ revision = 0
        /\ accepted = {}
ConcurrentWrite == /\ revision = 0
                   /\ revision' = 1
                   /\ UNCHANGED <<grant, accepted>>
Use == \E op \in Ops, request, scope, target, admin, principal \in BOOLEAN, svc \in DOMAIN Allowed :
  /\ op = grant \/ Mutation = "operation"
  /\ request \/ Mutation = "request"
  /\ scope \/ Mutation = "scope"
  /\ target \/ Mutation = "target"
  /\ principal \/ Mutation = "principal"
  /\ IF op \in AdminOps THEN admin \/ Mutation = "admin"
      ELSE op \in Allowed[svc] \/ Mutation = "service"
  /\ op # "update" \/ revision = 0 \/ Mutation = "cas"
  /\ accepted' = {<<op,request,scope,target,admin,principal,svc,revision>>}
  /\ UNCHANGED <<grant,revision>>
Next == ConcurrentWrite \/ Use
Bound == \A a \in accepted :
    /\ a[1] = grant /\ a[2] /\ a[3] /\ a[4] /\ a[6]
    /\ IF a[1] \in AdminOps THEN a[5] ELSE a[1] \in Allowed[a[7]]
    /\ a[1] = "update" => a[8] = 0
=========================================================================
