---------------------------- MODULE Addon ----------------------------
CONSTANT Broken
VARIABLES op, scope, failed, phase
vars == <<op, scope, failed, phase>>
Checks == {"restore","admin","member","request","target","operation",
           "version","digest","approve","enabled"}
Required == {"restore","request","target","operation"}
  \cup (IF scope = "team" THEN {"member"} ELSE {"admin"})
  \cup (IF op \in {"update","delete","execute"} THEN {"version"} ELSE {})
  \cup (IF op \in {"create","update"} THEN {"approve","digest"} ELSE {})
  \cup (IF op = "execute" THEN {"digest","enabled"} ELSE {})
Init == /\ op \in {"list","discover","create","update","delete","execute"}
        /\ scope \in {"team","admin"}
        /\ failed \in SUBSET {"restore","admin","member","operation","approve"}
        /\ phase = "entry"
Issue == /\ phase = "entry"
         /\ failed \cap Required \subseteq {Broken}
         /\ phase' = "granted"
         /\ UNCHANGED <<op,scope,failed>>
Race == /\ phase = "granted"
        /\ failed' \in SUBSET {"request","target","version","digest","enabled"}
        /\ phase' = "check"
        /\ UNCHANGED <<op,scope>>
Commit == /\ phase = "check"
          /\ failed \cap Required \subseteq {Broken}
          /\ phase' = "done"
          /\ UNCHANGED <<op,scope,failed>>
Binding == phase \in {"granted","done"} => failed \cap Required = {}
Spec == Init /\ [][Issue \/ Race \/ Commit]_vars
======================================================================
