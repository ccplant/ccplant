---- MODULE SlackIdentity ----
CONSTANT Fence
VARIABLES identity, revision, pending, issued, committed, used
vars == <<identity, revision, pending, issued, committed, used>>
Ops == {"read","link","unlink","verify"}
Targets == [request:{0,1}, owner:{0,1}, app:{0,1}, workspace:{0,1}, member:{0,1}, op:Ops]
Init == /\ identity = FALSE /\ revision = 0 /\ pending = TRUE
        /\ issued \in Ops /\ committed = FALSE
        /\ used \in Targets
Target == [request |-> 0, owner |-> 0, app |-> 0, workspace |-> 0, member |-> 0, op |-> issued]
Race == /\ revision = 0 /\ ~committed
        /\ revision' = 1 /\ pending' = FALSE
        /\ UNCHANGED <<identity, issued, committed, used>>
Commit == /\ ~committed /\ (~Fence \/ (revision = 0 /\ used = Target))
          /\ (issued = "verify" => pending)
          /\ committed' = TRUE
          /\ identity' = (issued \in {"link","verify"})
          /\ pending' = IF issued = "read" THEN pending ELSE FALSE
          /\ UNCHANGED <<revision, issued, used>>
Next == Race \/ Commit
Spec == Init /\ [][Next]_vars
Bound == committed => (revision = 0 /\ used = Target)
Consumed == (committed /\ issued = "verify") => (identity /\ ~pending)
Unlinked == (committed /\ issued = "unlink") => (~identity /\ ~pending)
====
