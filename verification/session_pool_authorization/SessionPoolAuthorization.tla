---- MODULE SessionPoolAuthorization ----
CONSTANT Broken
VARIABLES op, binding, scope, permission, manager, change, phase
params == <<op,binding,scope,permission,manager>>
Init == /\ op \in {"use","capacity","supplier","edit"}
        /\ binding \in {"use","manage","both","disabled"}
        /\ scope \in BOOLEAN
        /\ permission \in {"named","legacyMatch","genericOnly"}
        /\ manager \in BOOLEAN
        /\ change = "none" /\ phase = "start"
Role == binding = "both" \/ binding = IF op = "use" THEN "use" ELSE "manage"
Eligible(mode) ==
  /\ scope \/ mode = "scope"
  /\ permission # "genericOnly" \/ mode = "permission"
  /\ Role \/ mode = "role"
  /\ op # "supplier" \/ manager \/ mode = "manager"
Issue == /\ phase = "start" /\ Eligible(Broken)
         /\ phase' = "issued" /\ UNCHANGED <<params,change>>
Interleave == /\ phase = "issued"
              /\ change' \in {"none","stale","replay","cancelled","quota"}
              /\ phase' = "check" /\ UNCHANGED params
Current(mode) == change = "none" \/ change = mode \/ (change = "quota" /\ op # "use")
Commit == /\ phase = "check" /\ Current(Broken)
          /\ phase' = "done" /\ UNCHANGED <<params,change>>
Next == Issue \/ Interleave \/ Commit
Safe == phase = "done" => (Eligible("good") /\ Current("good"))
====
