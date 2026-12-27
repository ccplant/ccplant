----------------------- MODULE SettingsSecret -----------------------
EXTENDS Naturals
VARIABLES secret, linked, pending, observed, detached, grant, disclosure
vars == <<secret, linked, pending, observed, detached, grant, disclosure>>
Init == /\ secret = 1 /\ linked = TRUE /\ pending = FALSE /\ observed = 0
        /\ detached = FALSE /\ grant = [op |-> "none", active |-> FALSE, request |-> 1, owner |-> 1, id |-> 1] /\ disclosure = "none"
Observe == /\ secret > 0 /\ observed = 0 /\ observed' = secret
           /\ grant' \in [op: {"list","use","delete","both"},
                          request: {1,2}, owner: {1,2}, id: {1,2},
                          active: BOOLEAN]
           /\ UNCHANGED <<secret, linked, pending, detached, disclosure>>
Bound ==
         grant.active /\ grant.request = 1 /\ grant.owner = 1 /\ grant.id = 1
Read == /\ Bound /\ secret > 0 /\ grant.op \in {"list","use"}
        /\ disclosure' = IF grant.op = "list" THEN "metadata" ELSE "value"
        /\ UNCHANGED <<secret, linked, pending, observed, detached, grant>>
Race == /\ secret = 1 /\ secret' = 2
        /\ UNCHANGED <<linked, pending, observed, detached, grant, disclosure>>
Delete == /\ Bound /\ grant.op = "both" /\ observed = secret /\ secret > 0
          /\ secret' = 0 /\ pending' = TRUE
          /\ UNCHANGED <<linked, observed, detached, grant, disclosure>>
Detach == /\ pending /\ Bound /\ grant.op = "both"
          /\ linked' = FALSE /\ detached' = TRUE
          /\ UNCHANGED <<secret, pending, observed, grant, disclosure>>
Complete == /\ pending /\ ~linked /\ pending' = FALSE
            /\ UNCHANGED <<secret, linked, observed, detached, grant, disclosure>>
Next == Observe \/ Race \/ Read \/ Delete \/ Detach \/ Complete
Spec == Init /\ [][Next]_vars
ConflictPreservesLinks == secret > 0 => linked /\ ~pending /\ ~detached
Recoverable == (secret = 0 /\ linked) => pending
Authorized == (secret = 0 \/ detached) => Bound /\ grant.op = "both"
ReadAuthorized == /\ (disclosure = "value" => Bound /\ grant.op = "use")
                  /\ (disclosure = "metadata" => Bound /\ grant.op = "list")
=====================================================================
