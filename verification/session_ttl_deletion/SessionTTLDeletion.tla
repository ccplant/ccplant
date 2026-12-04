------------------------ MODULE SessionTTLDeletion ------------------------
EXTENDS Naturals

(***************************************************************************
Implementation map:
  Reserve / phase "":
    SessionController.startSession and sessionttl.KVRepository.Schedule
  ObserveActive / phase "scheduled":
    WorkerControlController.ExecuteSessionTTLDeletions and Reschedule
  BusyDeadline / phase reset:
    ExecuteSessionTTLDeletions when route/session status is running
  ActiveDeadline / delete:
    ExecuteSessionTTLDeletions and DeleteSession
***************************************************************************)

CONSTANT Broken
VARIABLES phase, status, armedAfterActive, busyDeadlineSeen,
          deletedStatus, deletedArmed, deletedAfterBusyDeadline

vars == <<phase, status, armedAfterActive, busyDeadlineSeen,
          deletedStatus, deletedArmed, deletedAfterBusyDeadline>>

Init ==
    /\ phase = IF Broken = "schedule-before-active" THEN "scheduled" ELSE "awaiting_active"
    /\ status = "creating"
    /\ armedAfterActive = FALSE
    /\ busyDeadlineSeen = FALSE
    /\ deletedStatus = ""
    /\ deletedArmed = FALSE
    /\ deletedAfterBusyDeadline = FALSE

StartWork ==
    /\ status \in {"creating", "active"}
    /\ status' = "running"
    /\ UNCHANGED <<phase, armedAfterActive, busyDeadlineSeen,
                    deletedStatus, deletedArmed, deletedAfterBusyDeadline>>

ObserveActive ==
    /\ status \in {"creating", "running"}
    /\ status' = "active"
    /\ IF phase = "awaiting_active"
          THEN /\ phase' = "scheduled"
               /\ armedAfterActive' = TRUE
               /\ busyDeadlineSeen' = FALSE
          ELSE /\ UNCHANGED <<phase, armedAfterActive, busyDeadlineSeen>>
    /\ UNCHANGED <<deletedStatus, deletedArmed, deletedAfterBusyDeadline>>

BusyDeadline ==
    /\ phase = "scheduled"
    /\ status \in {"creating", "running"}
    /\ IF Broken = "delete-while-running"
          THEN /\ phase' = "deleted"
               /\ deletedStatus' = status
               /\ deletedArmed' = armedAfterActive
               /\ deletedAfterBusyDeadline' = busyDeadlineSeen
               /\ UNCHANGED <<armedAfterActive, busyDeadlineSeen>>
          ELSE IF Broken = "retain-expired-deadline"
          THEN /\ phase' = "scheduled"
               /\ busyDeadlineSeen' = TRUE
               /\ UNCHANGED <<armedAfterActive, deletedStatus, deletedArmed,
                               deletedAfterBusyDeadline>>
          ELSE /\ phase' = "awaiting_active"
               /\ armedAfterActive' = FALSE
               /\ busyDeadlineSeen' = TRUE
               /\ UNCHANGED <<deletedStatus, deletedArmed, deletedAfterBusyDeadline>>
    /\ UNCHANGED status

ActiveDeadline ==
    /\ phase = "scheduled"
    /\ status = "active"
    /\ phase' = "deleted"
    /\ deletedStatus' = status
    /\ deletedArmed' = armedAfterActive
    /\ deletedAfterBusyDeadline' = busyDeadlineSeen
    /\ UNCHANGED <<status, armedAfterActive, busyDeadlineSeen>>

Next == StartWork \/ ObserveActive \/ BusyDeadline \/ ActiveDeadline
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in {"awaiting_active", "scheduled", "deleted"}
    /\ status \in {"creating", "running", "active"}
    /\ deletedStatus \in {"", "creating", "running", "active"}

NeverDeleteBusy == phase = "deleted" => deletedStatus = "active"
DeleteRequiresObservedActive == phase = "deleted" => deletedArmed
BusyDeadlineRequiresNewGrace == phase = "deleted" => ~deletedAfterBusyDeadline
=============================================================================
