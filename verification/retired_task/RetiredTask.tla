---- MODULE RetiredTask ----
CONSTANT Broken
VARIABLES actor, op, original, live, phase
params == <<actor,op,original>>
Kinds == {"plain","prefix","label","embedded"}
Init == /\ actor \in {"owner","team","other","admin","worker","none"}
        /\ op \in {"read","list","create","write","delete","batch","retry","proxy"}
        /\ original \in Kinds /\ live = original /\ phase = "start"
Queue == /\ phase = "start" /\ phase' = "queued" /\ UNCHANGED <<params,live>>
 \* The row at an already queued key may have been restored under a different owner.
Check == /\ phase = "queued" /\ phase' = "checking" /\ UNCHANGED params
         /\ IF op \in {"retry","write","delete","batch"} THEN live' \in Kinds ELSE live' = live
Permit == IF op = "proxy" THEN Broken = "proxy"
          ELSE \/ actor = "admin" /\ Broken = "admin"
               \/ /\ original \in {"plain", Broken}
                  /\ \/ live \in {"plain", Broken}
                     \/ op = "retry" /\ Broken = "replay"
                     \/ op \in {"write","delete","batch"} /\ Broken = "current"
Finish == /\ phase = "checking" /\ phase' = IF Permit THEN "committed" ELSE "denied"
          /\ UNCHANGED <<params,live>>
Next == Queue \/ Check \/ Finish
Safe == phase = "committed" => (original = "plain" /\ live = "plain" /\ op # "proxy")
====
