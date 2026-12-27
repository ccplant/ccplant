----------------------- MODULE APITokenAuthorization -----------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES op, who, scope, ceiling, explicit, phase, change
vars == <<op,who,scope,ceiling,explicit,phase,change>>
AdminOps == {"adminIssue","adminList","adminRevoke"}
Ops == {"issue","list","read","revoke"} \cup AdminOps
Init == /\ op \in Ops
        /\ who \in {"owner","creator","member","outsider","admin","service","otherService"}
        /\ scope \in {"personal","team"}
        /\ ceiling \in BOOLEAN
        /\ explicit \in BOOLEAN
        /\ phase = "request"
        /\ change = "none"

IssueScope == IF op \in AdminOps THEN scope = "personal" /\ who = "admin"
              ELSE IF scope = "personal" THEN who = "owner"
              ELSE who \in {"admin","creator","member","service"} /\
                   (op # "revoke" \/ who \in {"admin","creator"})
Grant == /\ phase = "request"
         /\ explicit \/ Broken = "legacy"
         /\ IssueScope \/ Broken = "scope"
         /\ op \notin {"issue","adminIssue"} \/ ceiling \/ Broken = "ceiling"
         /\ phase' = "granted"
         /\ UNCHANGED <<op,who,scope,ceiling,explicit,change>>
Use == /\ phase = "granted"
       /\ change' \in {"none","request","operation","target","cancel","owner","revision","recreated"}
       /\ phase' = "use"
       /\ UNCHANGED <<op,who,scope,ceiling,explicit>>
Commit == /\ phase = "use"
          /\ change = "none" \/ (Broken = "cas" /\ op = "revoke" /\ change = "recreated")
          /\ phase' = "done"
          /\ UNCHANGED <<op,who,scope,ceiling,explicit,change>>
Next == Grant \/ Use \/ Commit
Safe == phase = "done" =>
  /\ explicit /\ change = "none"
  /\ op \in {"issue","adminIssue"} => ceiling
  /\ op \in AdminOps => (who = "admin" /\ scope = "personal")
  /\ scope = "personal" /\ op \notin AdminOps => who = "owner"
  /\ scope = "team" => who \notin {"owner","outsider","otherService"}
  /\ scope = "team" /\ op = "revoke" => who \in {"creator","admin"}
=============================================================================
