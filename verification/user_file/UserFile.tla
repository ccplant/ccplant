--------------------------- MODULE UserFile ---------------------------
EXTENDS Naturals
VARIABLES grant, version, changed, revoked, result
vars == <<grant,version,changed,revoked,result>>
Ops == {"list","read","create","update","delete","use","sync"}
Writes == {"create","update","delete","sync"}
Init == /\ grant = "none" /\ version = 0 /\ changed = FALSE
        /\ revoked = FALSE /\ result = "pending"
Acquire == /\ grant = "none" /\ ~revoked
           /\ \E op \in Ops, actor \in {"personal","team","runtime"},
                  allowed \in BOOLEAN, target \in BOOLEAN :
                 /\ target /\ allowed
                 /\ IF op = "sync" THEN actor = "runtime" ELSE actor = "personal"
                 /\ grant' = op
           /\ UNCHANGED <<version,changed,revoked,result>>
Interleave == /\ grant # "none"
              /\ \/ /\ version < 2 /\ version' = version + 1
                    /\ UNCHANGED <<changed,revoked>>
                 \/ /\ changed' = TRUE /\ UNCHANGED <<version,revoked>>
                 \/ /\ revoked' = TRUE /\ UNCHANGED <<version,changed>>
              /\ UNCHANGED <<grant,result>>
Finish == /\ grant # "none"
          /\ \E op \in Ops :
               /\ grant = op /\ ~changed
               /\ op \in Writes => version = 0
               /\ result' = IF op \in {"read","list"} THEN "metadata" ELSE op
          /\ UNCHANGED <<grant,version,changed,revoked>>
Next == /\ result = "pending" /\ (Acquire \/ Interleave \/ Finish)
Safe == /\ (result # "pending" => ~changed)
        /\ (result \in Writes => version = 0 /\ result = grant)
        /\ (result = "use" => grant = "use")
        /\ result \notin {"list","read"}
=============================================================================
