-------------------------- MODULE GitHubConnection ---------------------------
EXTENDS Naturals
CONSTANT Mutation
Ops == {"admin", "identity", "login", "link", "broker", "cleanup"}
VARIABLES grant, changed, consumed, accepted
Init == /\ grant \in Ops /\ changed = FALSE /\ consumed = FALSE /\ accepted = {}
Change == /\ ~changed /\ changed' = TRUE /\ UNCHANGED <<grant, consumed, accepted>>
Use == \E op \in Ops, request, scope, target, principal, expired, worker \in BOOLEAN :
  /\ op = grant \/ Mutation = "operation"
  /\ request \/ Mutation = "request"
  /\ scope \/ Mutation = "scope"
  /\ target \/ Mutation = "target"
  /\ principal \/ Mutation = "principal"
  /\ (op = "cleanup") = expired \/ Mutation = "expired"
  /\ (op = "cleanup") = worker \/ Mutation = "worker"
  /\ ~changed \/ Mutation = "cas"
  /\ ~consumed \/ Mutation = "replay"
  /\ consumed' = (op \in {"login", "link"})
  /\ accepted' = {<<op,request,scope,target,principal,expired,worker,changed,consumed>>}
  /\ UNCHANGED <<grant,changed>>
Next == Change \/ Use
Bound == \A a \in accepted :
    /\ a[1] = grant /\ a[2] /\ a[3] /\ a[4] /\ a[5]
    /\ a[6] = (a[1] = "cleanup") /\ a[7] = (a[1] = "cleanup")
    /\ ~a[8] /\ ~a[9]
=============================================================================
