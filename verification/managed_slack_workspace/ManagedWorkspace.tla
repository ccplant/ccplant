------------------------ MODULE ManagedWorkspace ------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES current, first, stage, target, lost, allowed
vars == <<current,first,stage,target,lost,allowed>>
Teams == {"A","B"}
Guards == {"principal","operation","request","member","bot","channel","credential","connection"}
Init == /\ current = "" /\ first = "" /\ stage = "start"
        /\ target = "" /\ lost = {} /\ allowed = FALSE
Register == /\ stage = "start"
            /\ \E w \in Teams :
                 /\ current' = IF current = "" \/ Broken = "overwrite" THEN w ELSE current
                 /\ first' = IF first = "" THEN w ELSE first
            /\ UNCHANGED <<stage,target,lost,allowed>>
Issue == /\ current # "" /\ stage = "start"
         /\ target' \in Teams /\ stage' = "issued"
         /\ UNCHANGED <<current,first,lost,allowed>>
Invalidate == /\ stage = "issued" /\ lost = {}
              /\ \E g \in Guards : lost' = {g}
              /\ UNCHANGED <<stage,current,first,target,allowed>>
Commit == /\ stage = "issued" /\ stage' = "committed"
          /\ allowed' = ((current = target \/ Broken = "workspace") /\ lost \subseteq {Broken})
          /\ UNCHANGED <<current,first,target,lost>>
Next == Register \/ Issue \/ Invalidate \/ Commit
Spec == Init /\ [][Next]_vars
Bound == /\ current = first
         /\ allowed => (target = current /\ lost = {} /\ first # "")
PermitCurrent == (stage = "committed" /\ target = current /\ lost = {}) => allowed
============================================================================
