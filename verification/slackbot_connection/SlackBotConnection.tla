---------------------- MODULE SlackBotConnection ----------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES status, connection, workers, generation, workerGeneration,
          restartPending, managerStopped, forbiddenReconnect

vars == <<status, connection, workers, generation, workerGeneration,
          restartPending, managerStopped, forbiddenReconnect>>

Init ==
    /\ status = "active"
    /\ connection = "disconnected"
    /\ workers = 0
    /\ generation = 0
    /\ workerGeneration = 0
    /\ restartPending = FALSE
    /\ managerStopped = FALSE
    /\ forbiddenReconnect = FALSE

StartWorker ==
    /\ status = "active"
    /\ ~managerStopped
    /\ workers = 0 \/ Broken = "duplicate-worker"
    /\ workers' = workers + 1
    /\ connection' = "connecting"
    /\ workerGeneration' = generation
    /\ restartPending' = FALSE
    /\ UNCHANGED <<status, generation, managerStopped, forbiddenReconnect>>

Connected ==
    /\ workers = 1
    /\ connection \in {"connecting", "reconnecting"}
    /\ connection' = "connected"
    /\ UNCHANGED <<status, workers, generation, workerGeneration,
                   restartPending, managerStopped, forbiddenReconnect>>

ConnectionLost ==
    /\ workers = 1
    /\ connection = "connected"
    /\ connection' = "reconnecting"
    /\ UNCHANGED <<status, workers, generation, workerGeneration,
                   restartPending, managerStopped, forbiddenReconnect>>

Retry ==
    /\ workers = 1
    /\ connection = "reconnecting"
    /\ (status = "active" /\ ~managerStopped) \/ Broken = "retry-inactive"
    /\ connection' = "connecting"
    /\ forbiddenReconnect' = (forbiddenReconnect \/ status /= "active" \/ managerStopped)
    /\ UNCHANGED <<status, workers, generation, workerGeneration,
                   restartPending, managerStopped>>

Pause ==
    /\ status = "active"
    /\ status' = "paused"
    /\ UNCHANGED <<connection, workers, generation, workerGeneration,
                   restartPending, managerStopped, forbiddenReconnect>>

Resume ==
    /\ status = "paused"
    /\ ~managerStopped
    /\ status' = "active"
    /\ UNCHANGED <<connection, workers, generation, workerGeneration,
                   restartPending, managerStopped, forbiddenReconnect>>

Delete ==
    /\ status /= "deleted"
    /\ status' = "deleted"
    /\ UNCHANGED <<connection, workers, generation, workerGeneration,
                   restartPending, managerStopped, forbiddenReconnect>>

StopInactive ==
    /\ workers > 0
    /\ (status /= "active" \/ managerStopped)
    /\ workers' = 0
    /\ connection' = "stopped"
    /\ restartPending' = FALSE
    /\ UNCHANGED <<status, generation, workerGeneration,
                   managerStopped, forbiddenReconnect>>

Update ==
    /\ status = "active"
    /\ workers = 1
    /\ generation < 2
    /\ generation' = generation + 1
    /\ restartPending' = TRUE
    /\ IF Broken = "update-overlap"
          THEN /\ workers' = 2
               /\ connection' = "connecting"
               /\ workerGeneration' = generation + 1
          ELSE /\ workers' = 0
               /\ connection' = "stopped"
               /\ UNCHANGED workerGeneration
    /\ UNCHANGED <<status, managerStopped, forbiddenReconnect>>

StopManager ==
    /\ ~managerStopped
    /\ managerStopped' = TRUE
    /\ UNCHANGED <<status, connection, workers, generation,
                   workerGeneration, restartPending, forbiddenReconnect>>

Next == StartWorker \/ Connected \/ ConnectionLost \/ Retry \/ Pause
        \/ Resume \/ Delete \/ StopInactive \/ Update \/ StopManager

Spec == Init /\ [][Next]_vars

KnownStatus == status \in {"active", "paused", "deleted"}
KnownConnection == connection \in {"disconnected", "connecting", "connected",
                                    "reconnecting", "stopped"}
AtMostOneWorker == workers \in 0..1
NoInactiveReconnect == ~forbiddenReconnect
CurrentGenerationOwnsConnection ==
    connection \in {"connecting", "connected", "reconnecting"} =>
        workerGeneration = generation
=======================================================================
