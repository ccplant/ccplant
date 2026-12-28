----------------------------- MODULE Audit -----------------------------
CONSTANT Broken
VARIABLES op, denied, phase
vars == <<op, denied, phase>>
Reads == {"page", "api", "executor", "session"}
Actions == Reads \cup {"policy", "update", "append", "expire"}
Entry == IF op = "append" THEN {"generation","owner"}
         ELSE IF op = "expire" THEN {"expiry","owner"}
         ELSE {"admin","permission","restore"}
Boundary == {"tenant","target","request"}
           \cup (IF op \in {"update","expire"} THEN {"version"} ELSE {})
           \cup (IF op = "append" THEN {"generation"} ELSE {})
           \cup (IF op \in Reads THEN {"owner"} ELSE {})
Pass(checks) == denied \cap checks \subseteq {Broken}
Init == /\ op \in Actions /\ phase = "new"
        /\ denied \in SUBSET {"admin","permission","restore","owner","generation","expiry"}
Issue == /\ phase = "new" /\ Pass(Entry)
         /\ phase' = "issued" /\ UNCHANGED <<op,denied>>
Race == /\ phase = "issued"
        /\ denied' \in SUBSET (Boundary \cup {"sensitive"})
        /\ phase' = "check" /\ UNCHANGED op
Commit == /\ phase = "check" /\ Pass(Boundary)
          /\ phase' = IF op \in Reads /\ Pass({"sensitive"}) THEN "full" ELSE "limited"
          /\ UNCHANGED <<op,denied>>
Binding == /\ phase = "issued" => denied \cap Entry = {}
           /\ phase \in {"limited","full"} => denied \cap Boundary = {}
           /\ phase = "full" => "sensitive" \notin denied
Spec == Init /\ [][Issue \/ Race \/ Commit]_vars
========================================================================
