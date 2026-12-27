---------------- MODULE TeamMembership ----------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES age, refresh, source, invalid, applied, external, role
vars == <<age, refresh, source, invalid, applied, external, role>>
Gates == {"actor","request","operation","team","member","role","generation","lease","binding"}
Init == /\ age \in {4,5}
        /\ refresh \in {"failed","left","member"}
        /\ source \in {"direct","github"}
        /\ invalid \in Gates \cup {"none"}
        /\ applied = FALSE /\ external = FALSE /\ role = "member"
Fresh == age < 5 \/ refresh = "member"
Commit == /\ ~applied /\ (invalid = "none" \/ invalid = Broken)
          /\ applied' = TRUE /\ role' = "admin"
          /\ external' = ((source="github" \/ Broken="isolation") /\ (Fresh \/ Broken="expiry"))
          /\ UNCHANGED <<age,refresh,source,invalid>>
Next == Commit
Spec == Init /\ [][Next]_vars
Bound == (applied \/ role="admin") => invalid="none"
Expiry == external => Fresh
Isolation == external => source="github"
=========================================================
