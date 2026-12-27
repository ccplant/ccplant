----------------------- MODULE TeamAuthorization -----------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES state, op, role, evidence, reuse
vars == <<state, op, role, evidence, reuse>>
Ops == {"list","read","create","rename","bind","delete"}
Roles == {"admin","owner","member","outsider","service","legacyService","legacyMember"}
Init == /\ state = "start"
        /\ op \in Ops
        /\ role \in Roles
        /\ evidence \in BOOLEAN
        /\ reuse = "none"
Visible == role # "outsider"
MayManage == role \in {"admin","owner","legacyService","legacyMember"}
Allowed == CASE op = "create" -> role \notin {"service","legacyService"}
             [] op \in {"list","read"} -> Visible
             [] op = "bind" -> MayManage /\ (role = "admin" \/ (role # "legacyService" /\ evidence))
             [] OTHER -> MayManage
Issue == /\ state = "start"
         /\ (Allowed \/ (Broken = "owner" /\ role = "member"))
         /\ state' = "issued"
         /\ UNCHANGED <<role,op,evidence,reuse>>
Attempt == /\ state = "issued"
           /\ reuse' \in {"none","request","operation","target","canceled","owner","revision","recreated"}
           /\ state' = "attempted"
           /\ UNCHANGED <<role,op,evidence>>
Commit == /\ state = "attempted"
          /\ (reuse = "none" \/ (Broken = "cas" /\ reuse = "recreated"))
          /\ state' = "committed"
          /\ UNCHANGED <<op,role,evidence,reuse>>
Next == Issue \/ Attempt \/ Commit
Safe == state = "committed" => (Allowed /\ reuse = "none")
=============================================================================
