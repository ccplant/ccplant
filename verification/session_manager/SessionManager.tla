------------------------- MODULE SessionManager -------------------------
CONSTANT Broken
VARIABLES op, denied, phase
vars == <<op,denied,phase>>
Owned == {"register","list","read","update","delete","rotate","adminLogs"}
Control == {"logs","upgrade","restart"}
Connection == {"profile","heartbeat","version","commands","frames","workloadDelete"}
Persistence == {"upload","download","managedFiles","checkpoint","sandboxDomains"}
Actions == Owned \cup Control \cup Connection \cup Persistence \cup {"enroll"}
Entry == IF op \in Owned \cup Control THEN {"permission","scope","restore"}
          \cup (IF op = "adminLogs" THEN {"admin"} ELSE {})
         ELSE IF op = "enroll" THEN {"token","expiry"}
         ELSE {"manager","token","active"}
Boundary == {"request","target","operation"}
  \cup (IF op \in {"upload","download","managedFiles"} THEN {"allocation","registration"} ELSE {})
  \cup (IF op \in Persistence THEN {"manager","pool","runner","generation","active","token"} ELSE {})
  \cup (IF op \in {"enroll","update","rotate","delete"} THEN {"version"} ELSE {})
  \cup (IF op = "enroll" THEN {"expiry"} ELSE {})
  \cup (IF op \in Control THEN {"pool","active"} ELSE {})
  \cup (IF op \in Connection THEN {"manager","token","active"} ELSE {})
  \cup (IF op \in {"commands","frames","workloadDelete"} THEN {"stream"} ELSE {})
  \cup (IF op = "workloadDelete" THEN {"runner","pool","generation","route","emptyPayload"} ELSE {})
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
