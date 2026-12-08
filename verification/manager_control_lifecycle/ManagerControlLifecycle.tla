-------------------- MODULE ManagerControlLifecycle --------------------
EXTENDS Naturals
CONSTANT Mutation
VARIABLES route, runtimeConnected, managerConnected, operation, owner,
          result, applied, dataPath, everDeleted, terminalResults
vars == <<route, runtimeConnected, managerConnected, operation, owner,
          result, applied, dataPath, everDeleted, terminalResults>>

Init ==
  /\ route = "active"
  /\ runtimeConnected = TRUE
  /\ managerConnected = TRUE
  /\ operation = "none"
  /\ owner = "none"
  /\ result = "none"
  /\ applied = FALSE
  /\ dataPath = "none"
  /\ everDeleted = FALSE
  /\ terminalResults = 0

DataRequest ==
  /\ route \in {"active", "running"}
  /\ runtimeConnected
  /\ dataPath' = IF Mutation = "manager-data" THEN "manager" ELSE "runtime"
  /\ UNCHANGED <<route, runtimeConnected, managerConnected, operation, owner,
                  result, applied, everDeleted, terminalResults>>

Queue ==
  /\ operation = "none"
  /\ operation' \in {"suspend", "resume", "restart", "delete"}
  /\ owner' = "none" /\ result' = "none" /\ applied' = FALSE
  /\ UNCHANGED <<route, runtimeConnected, managerConnected, dataPath,
                  everDeleted, terminalResults>>

Claim ==
  /\ operation \in {"suspend", "resume", "restart", "delete"}
  /\ owner = "none" /\ result = "none" /\ managerConnected
  /\ owner' = IF Mutation = "wrong-owner" THEN "other-manager" ELSE "registered-manager"
  /\ UNCHANGED <<route, runtimeConnected, managerConnected, operation,
                  result, applied, dataPath, everDeleted, terminalResults>>

Execute ==
  /\ owner # "none" /\ result = "none" /\ managerConnected
  /\ result' \in {"ok", "error"}
  /\ terminalResults' = terminalResults + 1
  /\ UNCHANGED <<route, runtimeConnected, managerConnected, operation,
                  owner, applied, dataPath, everDeleted>>

Apply ==
  /\ result = "ok" /\ ~applied
  /\ route' = CASE operation = "suspend" -> "suspended"
                  [] operation = "delete" -> "deleted"
                  [] OTHER -> "active"
  /\ runtimeConnected' = IF operation \in {"suspend", "delete"} THEN FALSE ELSE runtimeConnected
  /\ applied' = TRUE
  /\ everDeleted' = (everDeleted \/ (operation = "delete"))
  /\ UNCHANGED <<managerConnected, operation, owner, result, dataPath, terminalResults>>

Disconnect ==
  /\ managerConnected
  /\ managerConnected' = FALSE
  /\ UNCHANGED <<route, runtimeConnected, operation, owner, result,
                  applied, dataPath, everDeleted, terminalResults>>

Reconnect ==
  /\ ~managerConnected
  /\ managerConnected' = TRUE
  /\ UNCHANGED <<route, runtimeConnected, operation, owner, result,
                  applied, dataPath, everDeleted, terminalResults>>

OfflineFinalize ==
  /\ Mutation = "offline-finalize" /\ ~managerConnected
  /\ operation = "delete" /\ result = "none"
  /\ route' = "deleted" /\ applied' = TRUE /\ everDeleted' = TRUE
  /\ runtimeConnected' = FALSE
  /\ UNCHANGED <<managerConnected, operation, owner, result, dataPath, terminalResults>>

DuplicateResult ==
  /\ Mutation = "duplicate-result" /\ result # "none"
  /\ terminalResults' = terminalResults + 1
  /\ UNCHANGED <<route, runtimeConnected, managerConnected, operation,
                  owner, result, applied, dataPath, everDeleted>>

Resurrect ==
  /\ Mutation = "resurrect" /\ everDeleted
  /\ route' = "active" /\ runtimeConnected' = TRUE
  /\ UNCHANGED <<managerConnected, operation, owner, result, applied,
                  dataPath, everDeleted, terminalResults>>

Next == DataRequest \/ Queue \/ Claim \/ Execute \/ Apply \/ Disconnect \/
        Reconnect \/ OfflineFinalize \/ DuplicateResult \/ Resurrect
Spec == Init /\ [][Next]_vars /\ SF_vars(Claim) /\ SF_vars(Execute) /\ WF_vars(Apply) /\ WF_vars(Reconnect)

DirectDataPlaneOnly == dataPath # "manager"
RegisteredOwnerOnly == owner \in {"none", "registered-manager"}
ApplyAfterSuccess == applied => result = "ok" /\ owner = "registered-manager"
DeleteAfterSuccess == route = "deleted" => operation = "delete" /\ result = "ok" /\ applied
NoResurrection == everDeleted => route = "deleted"
SingleTerminalResult == terminalResults <= 1
ConnectedQueueCompletes == (operation # "none" /\ managerConnected) ~> result # "none"
=============================================================================
