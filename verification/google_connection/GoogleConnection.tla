---- MODULE GoogleConnection ----
EXTENDS Naturals
CONSTANT Broken
VARIABLES operation, old, legacy, explicit, admin, request, target, owner,
          generation, live, used, commits, valid
vars == <<operation, old, legacy, explicit, admin, request, target, owner,
          generation, live, used, commits, valid>>
Init ==
    /\ operation \in {"admin", "identity", "callback"}
    /\ old \in BOOLEAN
    /\ legacy \in BOOLEAN
    /\ explicit \in BOOLEAN
    /\ admin \in BOOLEAN
    /\ request \in BOOLEAN
    /\ target \in BOOLEAN
    /\ owner \in BOOLEAN
    /\ generation = 0
    /\ live = TRUE
    /\ used = FALSE
    /\ commits = 0
    /\ valid = TRUE
Restored == IF old THEN legacy \/ (Broken = "restore" /\ explicit) ELSE explicit
Access == IF operation = "callback" THEN ~used \/ Broken = "consume"
          ELSE Restored /\ (operation # "admin" \/ admin \/ Broken = "admin")
Allowed ==
    /\ Access
    /\ request \/ Broken = "request"
    /\ target \/ Broken = "target"
    /\ owner \/ Broken = "owner"
    /\ generation = 0 \/ Broken = "version"
    /\ live
Commit ==
    /\ Allowed
    /\ commits < 2
    /\ commits' = commits + 1
    /\ used' = (operation = "callback")
    /\ valid' = (live /\ request /\ target /\ owner /\ generation = 0
                 /\ (operation = "callback" \/ ((IF old THEN legacy ELSE explicit)
                     /\ (operation # "admin" \/ admin))))
    /\ UNCHANGED <<operation, old, legacy, explicit, admin, request, target, owner, generation, live>>
Change ==
    /\ generation = 0
    /\ generation' = 1
    /\ UNCHANGED <<operation, old, legacy, explicit, admin, request, target, owner, live, used, commits, valid>>
Revoke ==
    /\ live
    /\ live' = FALSE
    /\ UNCHANGED <<operation, old, legacy, explicit, admin, request, target, owner, generation, used, commits, valid>>
Spec == Init /\ [][Commit \/ Change \/ Revoke]_vars
Binding == valid
OneUse == operation = "callback" => commits <= 1
====
