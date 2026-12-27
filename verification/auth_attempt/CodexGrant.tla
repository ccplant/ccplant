---------------------------- MODULE CodexGrant ----------------------------
EXTENDS Naturals
CONSTANT Broken
Ops == {"config","create","read","cancel","exchange","challenge","result","input","workerInput"}
Fields == {"request","owner","scope","attempt","manager","provider","payload"}
VARIABLES issued, accepted
Init == /\ issued \in Ops /\ accepted = {}
Use == \E op \in Ops, changed \in SUBSET Fields :
    /\ op = issued \/ Broken = "operation"
    /\ \A field \in Fields : field \notin changed \/ Broken = field
    /\ accepted' = {<<op, changed>>}
    /\ UNCHANGED issued
Bound == accepted \subseteq {<<issued, {}>>}
============================================================================
