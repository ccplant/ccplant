-------------------------- MODULE SessionRestart --------------------------
EXTENDS Naturals

CONSTANT Mutation
VARIABLES phase, owner, restartHeld, checkpointed, settingsApplied, runtimeReady,
          starts, ownerViolated, retryViolated, completed

vars == <<phase, owner, restartHeld, checkpointed, settingsApplied, runtimeReady,
          starts, ownerViolated, retryViolated, completed>>

Init == /\ phase = "ready" /\ owner = "none" /\ restartHeld = FALSE
        /\ checkpointed = FALSE /\ settingsApplied = FALSE /\ runtimeReady = TRUE
        /\ starts = 0 /\ ownerViolated = FALSE /\ retryViolated = FALSE /\ completed = 0

Begin(id) == /\ phase \in {"ready", "paused", "failed"} /\ completed < 2
             /\ phase' = "waiting_idle" /\ owner' = id /\ restartHeld' = TRUE
             /\ checkpointed' = FALSE /\ settingsApplied' = FALSE
             /\ runtimeReady' = FALSE /\ starts' = 0
             /\ UNCHANGED <<ownerViolated, retryViolated, completed>>

Pause == /\ phase = "waiting_idle"
         /\ phase' = "pausing" /\ runtimeReady' = FALSE
         /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied, starts,
                         ownerViolated, retryViolated, completed>>

Checkpoint == /\ phase = "pausing"
              /\ phase' = "process_paused" /\ checkpointed' = TRUE
              /\ UNCHANGED <<owner, restartHeld, settingsApplied, runtimeReady, starts,
                              ownerViolated, retryViolated, completed>>

Park == /\ phase = "process_paused"
        /\ phase' = "paused" /\ completed' = completed + 1
        /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied,
                        runtimeReady, starts, ownerViolated, retryViolated>>

Apply == /\ phase = "process_paused" \/ Mutation = "apply-before-checkpoint"
         /\ phase' = "restarting" /\ settingsApplied' = TRUE
         /\ UNCHANGED <<owner, restartHeld, checkpointed, runtimeReady, starts,
                         ownerViolated, retryViolated, completed>>

Resume == /\ phase = "restarting"
          /\ phase' = "resuming" /\ starts' = starts + 1
          /\ runtimeReady' = IF Mutation = "early-ready" THEN FALSE ELSE TRUE
          /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied,
                          ownerViolated, retryViolated, completed>>

Duplicate == /\ Mutation = "duplicate-owner" /\ phase = "resuming"
             /\ starts' = starts + 1
             /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                             runtimeReady, ownerViolated, retryViolated, completed>>

Publish == /\ phase = "resuming"
           /\ (runtimeReady = TRUE \/ Mutation = "early-ready")
           /\ phase' = "ready" /\ restartHeld' = FALSE /\ completed' = completed + 1
           /\ UNCHANGED <<owner, checkpointed, settingsApplied, runtimeReady,
                           starts, ownerViolated, retryViolated>>

Fail == /\ phase \in {"waiting_idle", "pausing", "process_paused", "restarting", "resuming"}
        /\ phase' = "failed"
        /\ restartHeld' = IF Mutation = "rollback-unholds" THEN FALSE ELSE TRUE
        /\ UNCHANGED <<owner, checkpointed, settingsApplied, runtimeReady, starts,
                        ownerViolated, retryViolated, completed>>

Steal == /\ Mutation = "steal-owner"
         /\ phase \in {"waiting_idle", "pausing", "process_paused", "restarting", "resuming"}
         /\ owner' = IF owner = "r1" THEN "r2" ELSE "r1"
         /\ ownerViolated' = TRUE
         /\ UNCHANGED <<phase, restartHeld, checkpointed, settingsApplied, runtimeReady,
                         starts, retryViolated, completed>>

StaleRetry == /\ Mutation = "join-completed"
              /\ phase \in {"ready", "paused", "failed"} /\ owner # "none"
              /\ retryViolated' = TRUE
              /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                              runtimeReady, starts, ownerViolated, completed>>

Done == /\ completed = 2 /\ UNCHANGED vars

Next == (\E id \in {"r1", "r2"}: Begin(id)) \/ Pause \/ Checkpoint \/
        Park \/ Apply \/ Resume \/ Duplicate \/ Publish \/ Fail \/ Steal \/ StaleRetry \/ Done
Spec == Init /\ [][Next]_vars

SingleGeneration == starts <= 1
SettingsAfterCheckpoint == settingsApplied => checkpointed
ReadyRestored == phase = "ready" => runtimeReady = TRUE
FailureKeepsHold == phase = "failed" => restartHeld = TRUE
OwnerStable == ownerViolated = FALSE
RetryOnlyInFlight == retryViolated = FALSE
=============================================================================
