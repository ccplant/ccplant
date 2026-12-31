----------------------- MODULE AllocationGrants -----------------------
EXTENDS Naturals
CONSTANT Fault
VARIABLES phase, op, observed, current, released
vars == <<phase, op, observed, current, released>>
Ops == {"submit","claim","settings","recover","ack","fail","retry","cancel","provision","report"}
Common == {"subject","session","request","operation","allocation","generation","status"}
Checks(o) == Common \cup
    CASE o \in {"settings","ack","fail"} -> {"pool","runner","lease","expiry"}
      [] o = "recover" -> {"pool","runner","registration","proof","configuration","route","supplier"}
      [] o \in {"claim","cancel","retry"} -> {"pool","runner"}
      [] o \in {"provision","report"} -> {"runner"}
      [] OTHER -> {"pool"}
Init == /\ phase = "issued"
        /\ op \in Ops
        /\ observed = [k \in Checks(op) |-> 1]
        /\ current = observed
        /\ released = FALSE
Interleave ==
    /\ phase = "issued"
    /\ phase' \in {"stable","cancel","retry","recreate"} \cup Checks(op)
    /\ current' = CASE phase' = "cancel" -> [current EXCEPT !["status"] = 0]
                     [] phase' = "retry" -> [current EXCEPT !["generation"] = 2]
                     [] phase' = "recreate" -> [current EXCEPT !["allocation"] = 2]
                     [] phase' \in Checks(op) -> [current EXCEPT ![phase'] = 2]
                     [] OTHER -> current
    /\ UNCHANGED <<op, observed, released>>
Commit ==
    /\ phase \notin {"issued","done"}
    /\ released' = (\A k \in Checks(op) \ {Fault} : current[k] = observed[k])
    /\ phase' = "done"
    /\ UNCHANGED <<op, observed, current>>
Spec == Init /\ [][Interleave \/ Commit]_vars
Safe == phase = "done" => (released <=> observed = current)
=======================================================================
