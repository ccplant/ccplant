------------------------- MODULE SlackBot -------------------------
CONSTANT Broken
VARIABLES op, denied, phase
vars == <<op,denied,phase>>
Public == {"create","list","read","update","delete","transfer","simulate","execute","connection","identities"}
Service == {"worker","resolve","dispatch"}
Actions == Public \cup Service
Entry == IF op \in Public THEN {"permission","scope","restore"}
         ELSE {"worker","scope","active"}
Boundary == {"request","target","operation"}
  \cup (IF op # "create" THEN {"generation"} ELSE {})
  \cup (IF op = "transfer" THEN {"destination"} ELSE {})
  \cup (IF op = "identities" THEN {"identities"} ELSE {})
  \cup (IF op \in {"connection","resolve"} THEN {"credential"} ELSE {})
  \cup (IF op \in {"create","update","dispatch"} THEN {"reference"} ELSE {})
  \cup (IF op = "dispatch" THEN {"digest"} ELSE {})
Pass(checks) == denied \cap checks \subseteq {Broken}
Init == /\ op \in Actions /\ phase = "new" /\ denied \in SUBSET Entry
Issue == /\ phase = "new" /\ Pass(Entry)
         /\ phase' = "issued" /\ UNCHANGED <<op,denied>>
Race == /\ phase = "issued" /\ denied' \in SUBSET Boundary
        /\ phase' = "check" /\ UNCHANGED op
Commit == /\ phase = "check" /\ Pass(Boundary)
          /\ phase' = "committed" /\ UNCHANGED <<op,denied>>
Binding == /\ phase = "issued" => denied \cap Entry = {}
           /\ phase = "committed" => denied \cap Boundary = {}
Spec == Init /\ [][Issue \/ Race \/ Commit]_vars
========================================================================
