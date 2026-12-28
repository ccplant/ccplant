------------------------- MODULE ShareGrant -------------------------
EXTENDS Naturals
CONSTANT Mutation
VARIABLES issued, current, accepted
vars == <<issued, current, accepted>>
Ops == {"create","read","update","revoke","view","prompt"}
Init == /\ issued \in Ops /\ current = "original" /\ accepted = {}
Change == /\ current = "original"
          /\ current' \in {"rotated","revoked","expired"}
          /\ UNCHANGED <<issued, accepted>>
Dispatch == \E op \in Ops, request, target, scope \in BOOLEAN :
  /\ (op = issued \/ Mutation = "operation")
  /\ (request \/ Mutation = "request")
  /\ (target \/ Mutation = "target")
  /\ (scope \/ Mutation = "scope")
  /\ (current = "original" \/ Mutation = current)
  /\ accepted' = {<<op, request, target, scope, current>>}
  /\ UNCHANGED <<current,issued>>
Next == Change \/ Dispatch
Bound == accepted \subseteq {<<issued, TRUE, TRUE, TRUE, "original">>}
=======================================================================
