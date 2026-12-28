---- MODULE StorageGrant ----
EXTENDS Naturals
CONSTANT Mutation
VARIABLES grant, unsafe
vars == <<grant,unsafe>>
\* Two authenticated requests per owner and one request without permission.
Requests == 0..4
Owner(r) == r % 2
Ops == {"read","put","delete","attach"}
Permitted(r, op) == r < 4 /\ (r < 2 \/ op = "read")
Targets == [id:0..1, scope:0..1, path:0..1, incarnation:0..1]
NoGrant == [req |-> 5, op |-> "none", target |-> [id |-> 0, scope |-> 0, path |-> 0, incarnation |-> 0]]
Init == /\ grant = NoGrant /\ unsafe = FALSE
Issue == /\ grant = NoGrant
         /\ \E r \in Requests, op \in Ops, t \in Targets:
            /\ Permitted(r,op) \/ Mutation = "permission"
            /\ Owner(r) = t.scope
            /\ grant' = [req |-> r, op |-> op, target |-> t]
         /\ UNCHANGED unsafe
Commit == /\ grant # NoGrant
          /\ \E r \in Requests, op \in Ops, t \in Targets:
             /\ r = grant.req \/ Mutation = "request"
             /\ op = grant.op \/ Mutation = "operation"
             /\ t = grant.target \/ Mutation = "target"
             /\ unsafe' = (~Permitted(r,op) \/ Owner(r) # t.scope \/
                           r # grant.req \/ op # grant.op \/ t # grant.target)
          /\ grant' = NoGrant
Spec == Init /\ [][Issue \/ Commit]_vars
BoundCommit == ~unsafe
====
