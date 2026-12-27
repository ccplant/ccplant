-------------------------- MODULE WorkerAuthorization --------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES actor, op, target, phase, change
vars == <<actor, op, target, phase, change>>
Stock == {"count","create","purge"}
Lease == {"acquire","renew","release"}
Copy == {"readNamed","createNamed","overwriteNamed"}
Ops == Stock \cup Lease \cup Copy \cup {"resolve"}
Init == /\ actor \in {"control","slack","operator","admin","absent"}
        /\ op \in Ops
        /\ target \in {"system","socket","named","user","team","missing","foreign"}
        /\ phase = "entry"
        /\ change = "none"
Role == CASE op \in Stock -> actor = "control"
          [] op \in Lease -> IF target = "socket" THEN actor = "slack" ELSE actor = "control"
          [] op \in Copy -> actor = "operator"
          [] OTHER -> actor = "slack"
Scope == CASE op \in Stock -> target = "system"
           [] op \in Lease -> target \in {"system","socket"}
           [] op \in Copy -> target = "named"
           [] OTHER -> target \in {"user","team"}
Issue == /\ phase = "entry"
         /\ (Role \/ Broken = "role") /\ (Scope \/ Broken = "scope")
         /\ phase' = "issued"
         /\ UNCHANGED <<actor, op, target, change>>
Race == /\ phase = "issued"
        /\ change' \in {"none","replay","cancelled","target","operation"}
             \cup (IF op = "resolve" \/ op \in Copy THEN {"stale"} ELSE {})
             \cup (IF op \in Lease THEN {"holder"} ELSE {})
        /\ phase' = "check"
        /\ UNCHANGED <<actor, op, target>>
Use == /\ phase = "check"
       /\ phase' = IF change = "none" \/ change = Broken THEN "done" ELSE "denied"
       /\ UNCHANGED <<actor, op, target, change>>
Next == Issue \/ Race \/ Use
Safe == phase = "done" => Role /\ Scope /\ change = "none"
=============================================================================
