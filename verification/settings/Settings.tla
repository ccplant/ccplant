---------------------------- MODULE Settings ----------------------------
EXTENDS Naturals, TLC
CONSTANT Fault
VARIABLES target, principal, op, permission, source, race, granted
vars == <<target,principal,op,permission,source,race,granted>>
Owners == {"self","foreign","member","team","base","missing"}
Actions == {"list","read","write","delete"}
Init == /\ target \in Owners
        /\ principal \in {"user","admin","launch","none"}
        /\ op \in Actions
        /\ permission \in BOOLEAN
        /\ source \in {"exact","legacy","alias","absent"}
        /\ race \in {"ok","request","target","operation","cancel","update","recreate"}
        /\ granted = FALSE
Check == /\ (source \in {"exact","legacy"} \/ Fault="alias")
         /\ (target # "missing" \/ Fault="missing")
         /\ IF principal="launch" THEN op="read" \/ Fault="service"
            ELSE /\ principal \in {"admin","user"} \/ Fault="anonymous"
                 /\ permission \/ Fault="permission"
                 /\ target \in {"self","member"} \/ (principal="admin" /\ op#"list" /\ target \in {"team","base"})
                    \/ Fault="scope"
         /\ race="ok" \/ race=Fault
Next == /\ ~granted /\ Check /\ granted'=TRUE
        /\ UNCHANGED <<target,principal,op,permission,source,race>>
Safe == granted =>
 /\ source # "absent" /\ source # "alias" /\ race="ok"
 /\ target \in {"self","foreign","member","team","base"}
 /\ CASE principal="launch" -> op="read"
      [] principal="none" -> FALSE
      [] OTHER -> permission /\ target#"foreign" /\
                   (target \notin {"team","base"} \/ (principal="admin" /\ op#"list"))
Spec == Init /\ [][Next]_vars
=============================================================================
