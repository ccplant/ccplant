-------------------------- MODULE SessionRestart --------------------------
EXTENDS Naturals

CONSTANT Mutation
VARIABLES phase, owner, restartHeld, checkpointed, settingsApplied, runtimeReady,
          starts, ownerViolated, retryViolated, completed, busy, force, cancelOnly

vars == <<phase, owner, restartHeld, checkpointed, settingsApplied, runtimeReady,
          starts, ownerViolated, retryViolated, completed, busy, force, cancelOnly>>

Init == /\ phase = "ready" /\ owner = "none" /\ restartHeld = FALSE
        /\ checkpointed = FALSE /\ settingsApplied = FALSE /\ runtimeReady = TRUE
        /\ starts = 0 /\ ownerViolated = FALSE /\ retryViolated = FALSE /\ completed = 0
        /\ busy = FALSE /\ force = FALSE /\ cancelOnly = FALSE

Begin(id, forceRequested) == /\ phase \in {"ready", "paused", "failed"} /\ completed < 2
             /\ phase' = "waiting_idle" /\ owner' = id /\ restartHeld' = TRUE
             /\ checkpointed' = FALSE /\ settingsApplied' = FALSE
             /\ runtimeReady' = FALSE /\ starts' = 0 /\ busy' = TRUE
             /\ force' = forceRequested /\ cancelOnly' = FALSE
             /\ UNCHANGED <<ownerViolated, retryViolated, completed>>

Pause == /\ phase = "waiting_idle"
         /\ (~busy \/ force)
         /\ phase' = "pausing" /\ runtimeReady' = FALSE /\ busy' = FALSE
         /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied, starts,
                         ownerViolated, retryViolated, completed, force, cancelOnly>>

BecomeIdle == /\ phase = "waiting_idle" /\ busy /\ ~force
              /\ busy' = FALSE
              /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                              runtimeReady, starts, ownerViolated, retryViolated,
                              completed, force, cancelOnly>>

ForceAsCancel == /\ Mutation = "force-is-cancel" /\ phase = "waiting_idle" /\ busy /\ force
                 /\ cancelOnly' = TRUE /\ busy' = FALSE
                 /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                                 runtimeReady, starts, ownerViolated, retryViolated,
                                 completed, force>>

Checkpoint == /\ phase = "pausing"
              /\ phase' = "process_paused" /\ checkpointed' = TRUE
              /\ UNCHANGED <<owner, restartHeld, settingsApplied, runtimeReady, starts,
                              ownerViolated, retryViolated, completed, busy, force, cancelOnly>>

Park == /\ phase = "process_paused"
        /\ phase' = "paused" /\ completed' = completed + 1
        /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied,
                        runtimeReady, starts, ownerViolated, retryViolated, busy, force, cancelOnly>>

Apply == /\ phase = "process_paused" \/ Mutation = "apply-before-checkpoint"
         /\ phase' = "restarting" /\ settingsApplied' = TRUE
         /\ UNCHANGED <<owner, restartHeld, checkpointed, runtimeReady, starts,
                         ownerViolated, retryViolated, completed, busy, force, cancelOnly>>

Resume == /\ phase = "restarting"
          /\ phase' = "resuming" /\ starts' = starts + 1
          /\ runtimeReady' = IF Mutation = "early-ready" THEN FALSE ELSE TRUE
          /\ UNCHANGED <<owner, restartHeld, checkpointed, settingsApplied,
                          ownerViolated, retryViolated, completed, busy, force, cancelOnly>>

Duplicate == /\ Mutation = "duplicate-owner" /\ phase = "resuming"
             /\ starts' = starts + 1
             /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                             runtimeReady, ownerViolated, retryViolated, completed,
                             busy, force, cancelOnly>>

Publish == /\ phase = "resuming"
           /\ (runtimeReady = TRUE \/ Mutation = "early-ready")
           /\ phase' = "ready" /\ restartHeld' = FALSE /\ completed' = completed + 1
           /\ UNCHANGED <<owner, checkpointed, settingsApplied, runtimeReady,
                           starts, ownerViolated, retryViolated, busy, force, cancelOnly>>

Fail == /\ phase \in {"waiting_idle", "pausing", "process_paused", "restarting", "resuming"}
        /\ phase' = "failed"
        /\ restartHeld' = IF Mutation = "rollback-unholds" THEN FALSE ELSE TRUE
        /\ UNCHANGED <<owner, checkpointed, settingsApplied, runtimeReady, starts,
                        ownerViolated, retryViolated, completed, busy, force, cancelOnly>>

Steal == /\ Mutation = "steal-owner"
         /\ phase \in {"waiting_idle", "pausing", "process_paused", "restarting", "resuming"}
         /\ owner' = IF owner = "r1" THEN "r2" ELSE "r1"
         /\ ownerViolated' = TRUE
         /\ UNCHANGED <<phase, restartHeld, checkpointed, settingsApplied, runtimeReady,
                         starts, retryViolated, completed, busy, force, cancelOnly>>

StaleRetry == /\ Mutation = "join-completed"
              /\ phase \in {"ready", "paused", "failed"} /\ owner # "none"
              /\ retryViolated' = TRUE
              /\ UNCHANGED <<phase, owner, restartHeld, checkpointed, settingsApplied,
                              runtimeReady, starts, ownerViolated, completed,
                              busy, force, cancelOnly>>

Done == /\ completed = 2 /\ UNCHANGED vars

Next == (\E id \in {"r1", "r2"}, forceRequested \in BOOLEAN: Begin(id, forceRequested))
        \/ BecomeIdle \/ Pause \/ ForceAsCancel \/ Checkpoint
        \/ Park \/ Apply \/ Resume \/ Duplicate \/ Publish \/ Fail \/ Steal \/ StaleRetry \/ Done
Spec == Init /\ [][Next]_vars

SingleGeneration == starts <= 1
SettingsAfterCheckpoint == settingsApplied => checkpointed
ReadyRestored == phase = "ready" => runtimeReady = TRUE
FailureKeepsHold == phase = "failed" => restartHeld = TRUE
OwnerStable == ownerViolated = FALSE
RetryOnlyInFlight == retryViolated = FALSE
ForceStopsProcess == ~(force /\ cancelOnly)
=============================================================================
