----------------------- MODULE SessionGrant -----------------------
CONSTANT Mutation
VARIABLES actor, failed, phase
vars == <<actor, failed, phase>>
Actors == {"parent", "user", "share", "worker", "slack", "runtime", "state"}
Common == {"operation", "request", "target", "scope", "principal", "expired"}
RunnerChecks == {"assignment", "generation", "manager", "registration", "pool", "runner", "status", "phase", "queue"}
Checks == Common \cup CASE actor \in {"runtime", "state"} -> RunnerChecks
                       [] actor = "share" -> {"share"}
                       [] actor = "slack" -> {"assignment"}
                       [] actor = "parent" -> {"lifecycle", "forwardedScope"}
                       [] OTHER -> {}
Init == actor \in Actors /\ failed = "valid" /\ phase = "lookup"
Invalidate == /\ phase \in {"lookup", "waiting"}
              /\ failed = "valid" /\ failed' \in Checks
              /\ UNCHANGED <<phase, actor>>
Advance == /\ phase \in {"lookup", "waiting"}
           /\ failed \notin (Checks \ {Mutation})
           /\ phase' = IF phase = "lookup" THEN "waiting" ELSE "committed"
           /\ UNCHANGED <<actor, failed>>
Next == Invalidate \/ Advance
Spec == Init /\ [][Next]_vars
Bound == phase = "committed" => failed = "valid"
===================================================================
