-------------------- MODULE SessionRestartCoordination --------------------
EXTENDS Naturals

CONSTANT Mutation
VARIABLES session, configPhase, configRev, configOwner, hold,
          suspendOwner, checkpointGen, settingsGen,
          provisionGen, provisionStatus, provisionOwner,
          workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
          deleted, ownerViolated

vars == <<session, configPhase, configRev, configOwner, hold,
          suspendOwner, checkpointGen, settingsGen,
          provisionGen, provisionStatus, provisionOwner,
          workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
          deleted, ownerViolated>>

Init == /\ session = "active" /\ configPhase = "ready" /\ configRev = 0
        /\ configOwner = "none" /\ hold = FALSE /\ suspendOwner = FALSE
        /\ checkpointGen = 0 /\ settingsGen = 0
        /\ provisionGen = 0 /\ provisionStatus = "none"
        /\ provisionOwner = "none" /\ workloadUID = 1
        /\ runtimeGen = 0 /\ runtimeReadyGen = 0 /\ runtimeStarts = 0
        /\ deleted = FALSE /\ ownerViolated = FALSE

BeginRestart(id) ==
  /\ ~deleted /\ configRev < 2
  /\ configPhase \in {"ready", "paused", "failed"}
  /\ (~suspendOwner \/ Mutation = "dual-ownership")
  /\ configPhase' = "waiting_idle" /\ configRev' = configRev + 1
  /\ configOwner' = id /\ hold' = TRUE /\ runtimeStarts' = 0
  /\ provisionStatus' = "none" /\ provisionOwner' = "none"
  /\ UNCHANGED <<session, suspendOwner, checkpointGen, settingsGen,
                  provisionGen, workloadUID, runtimeGen, runtimeReadyGen,
                  deleted, ownerViolated>>

AcquireSuspend ==
  /\ ~deleted /\ session = "active" /\ ~suspendOwner
  /\ (~hold \/ Mutation = "dual-ownership")
  /\ suspendOwner' = TRUE
  /\ UNCHANGED <<session, configPhase, configRev, configOwner, hold,
                  checkpointGen, settingsGen, provisionGen, provisionStatus,
                  provisionOwner, workloadUID, runtimeGen, runtimeReadyGen,
                  runtimeStarts, deleted, ownerViolated>>

PauseAndCheckpoint ==
  /\ configPhase = "waiting_idle" /\ hold /\ ~suspendOwner /\ ~deleted
  /\ configPhase' = "process_paused" /\ checkpointGen' = configRev
  /\ UNCHANGED <<session, configRev, configOwner, hold, suspendOwner,
                  settingsGen, provisionGen, provisionStatus, provisionOwner,
                  workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
                  deleted, ownerViolated>>

ApplySettings ==
  /\ ~deleted
  /\ (configPhase = "process_paused" \/ Mutation = "apply-before-checkpoint")
  /\ configPhase' = "restarting" /\ settingsGen' = configRev
  /\ UNCHANGED <<session, configRev, configOwner, hold, suspendOwner,
                  checkpointGen, provisionGen, provisionStatus, provisionOwner,
                  workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
                  deleted, ownerViolated>>

CreateProvision ==
  /\ configPhase = "restarting" /\ settingsGen = configRev /\ ~deleted
  /\ provisionGen' = configRev /\ provisionStatus' = "pending"
  /\ provisionOwner' = "none"
  /\ UNCHANGED <<session, configPhase, configRev, configOwner, hold,
                  suspendOwner, checkpointGen, settingsGen, workloadUID,
                  runtimeGen, runtimeReadyGen, runtimeStarts, deleted,
                  ownerViolated>>

ClaimProvision(pod) ==
  /\ provisionStatus = "pending" /\ ~deleted
  /\ provisionStatus' = "claimed" /\ provisionOwner' = pod
  /\ UNCHANGED <<session, configPhase, configRev, configOwner, hold,
                  suspendOwner, checkpointGen, settingsGen, provisionGen,
                  workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
                  deleted, ownerViolated>>

CompleteProvision(pod) ==
  /\ provisionStatus = "claimed" /\ ~deleted
  /\ (pod = provisionOwner \/ Mutation = "stale-provision")
  /\ provisionStatus' = "ready"
  /\ provisionGen' = IF pod = provisionOwner THEN provisionGen ELSE 0
  /\ UNCHANGED <<session, configPhase, configRev, configOwner, hold,
                  suspendOwner, checkpointGen, settingsGen, provisionOwner,
                  workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
                  deleted, ownerViolated>>

StartRuntime ==
  /\ configPhase = "restarting" /\ provisionStatus = "ready" /\ ~deleted
  /\ (provisionGen = configRev \/ Mutation = "stale-provision")
  /\ configPhase' = "resuming" /\ workloadUID' = workloadUID + 1
  /\ runtimeGen' = provisionGen /\ runtimeStarts' = runtimeStarts + 1
  /\ session' = "active"
  /\ UNCHANGED <<configRev, configOwner, hold, suspendOwner, checkpointGen,
                  settingsGen, provisionGen, provisionStatus, provisionOwner,
                  runtimeReadyGen, deleted, ownerViolated>>

DuplicateRuntime ==
  /\ Mutation = "duplicate-runtime" /\ configPhase = "resuming"
  /\ runtimeStarts' = runtimeStarts + 1 /\ workloadUID' = workloadUID + 1
  /\ UNCHANGED <<session, configPhase, configRev, configOwner, hold,
                  suspendOwner, checkpointGen, settingsGen, provisionGen,
                  provisionStatus, provisionOwner, runtimeGen, runtimeReadyGen,
                  deleted, ownerViolated>>

PublishReady(gen) ==
  /\ configPhase = "resuming" /\ ~deleted
  /\ (gen = runtimeGen \/ Mutation = "stale-ready")
  /\ configPhase' = "ready" /\ hold' = FALSE /\ runtimeReadyGen' = gen
  /\ UNCHANGED <<session, configRev, configOwner, suspendOwner,
                  checkpointGen, settingsGen, provisionGen, provisionStatus,
                  provisionOwner, workloadUID, runtimeGen, runtimeStarts,
                  deleted, ownerViolated>>

Fail ==
  /\ configPhase \in {"waiting_idle", "process_paused", "restarting", "resuming"}
  /\ configPhase' = "failed"
  /\ hold' = IF Mutation = "failure-unholds" THEN FALSE ELSE TRUE
  /\ UNCHANGED <<session, configRev, configOwner, suspendOwner,
                  checkpointGen, settingsGen, provisionGen, provisionStatus,
                  provisionOwner, workloadUID, runtimeGen, runtimeReadyGen,
                  runtimeStarts, deleted, ownerViolated>>

StealOwner ==
  /\ Mutation = "owner-theft"
  /\ configPhase \in {"waiting_idle", "process_paused", "restarting", "resuming"}
  /\ configOwner' = IF configOwner = "r1" THEN "r2" ELSE "r1"
  /\ ownerViolated' = TRUE
  /\ UNCHANGED <<session, configPhase, configRev, hold, suspendOwner,
                  checkpointGen, settingsGen, provisionGen, provisionStatus,
                  provisionOwner, workloadUID, runtimeGen, runtimeReadyGen,
                  runtimeStarts, deleted>>

SuspendCommit ==
  /\ suspendOwner /\ ~deleted
  /\ session' = "suspended" /\ suspendOwner' = FALSE /\ workloadUID' = 0
  /\ UNCHANGED <<configPhase, configRev, configOwner, hold, checkpointGen,
                  settingsGen, provisionGen, provisionStatus, provisionOwner,
                  runtimeGen, runtimeReadyGen, runtimeStarts, deleted,
                  ownerViolated>>

BeginDelete ==
  /\ ~deleted
  /\ session' = "terminating" /\ configPhase' = "deleting" /\ hold' = TRUE
  /\ suspendOwner' = FALSE
  /\ UNCHANGED <<configRev, configOwner, checkpointGen,
                  settingsGen, provisionGen, provisionStatus, provisionOwner,
                  workloadUID, runtimeGen, runtimeReadyGen, runtimeStarts,
                  deleted, ownerViolated>>

FinishDelete ==
  /\ session = "terminating"
  /\ session' = "terminated" /\ configPhase' = "deleted" /\ deleted' = TRUE
  /\ workloadUID' = 0 /\ provisionStatus' = "none"
  /\ UNCHANGED <<configRev, configOwner, hold, suspendOwner, checkpointGen,
                  settingsGen, provisionGen, provisionOwner, runtimeGen,
                  runtimeReadyGen, runtimeStarts, ownerViolated>>

ReviveAfterDelete ==
  /\ Mutation = "delete-revive" /\ deleted
  /\ session' = "active" /\ configPhase' = "ready" /\ hold' = FALSE
  /\ workloadUID' = 1
  /\ UNCHANGED <<configRev, configOwner, suspendOwner, checkpointGen,
                  settingsGen, provisionGen, provisionStatus, provisionOwner,
                  runtimeGen, runtimeReadyGen, runtimeStarts, deleted,
                  ownerViolated>>

Next == (\E id \in {"r1", "r2"}: BeginRestart(id)) \/ AcquireSuspend \/
        PauseAndCheckpoint \/ ApplySettings \/ CreateProvision \/
        (\E pod \in {"p1", "p2"}: ClaimProvision(pod)) \/
        (\E pod \in {"p1", "p2"}: CompleteProvision(pod)) \/
        StartRuntime \/ DuplicateRuntime \/
        (\E gen \in 0..2: PublishReady(gen)) \/ Fail \/ StealOwner \/
        SuspendCommit \/ BeginDelete \/ FinishDelete \/ ReviveAfterDelete

Spec == Init /\ [][Next]_vars

NoDualOwnership == ~(hold /\ suspendOwner)
SettingsAfterCheckpoint == settingsGen <= checkpointGen
ReadyMatchesGeneration == configPhase = "ready" =>
  (runtimeReadyGen = configRev /\ settingsGen = configRev /\ checkpointGen = configRev)
ProvisionMatchesRestart == configPhase = "resuming" => runtimeGen = configRev
SingleRuntimeGeneration == runtimeStarts <= 1
FailureKeepsHold == configPhase = "failed" => hold
DeletedNeverRevives == deleted => session = "terminated" /\ configPhase = "deleted" /\ workloadUID = 0
OwnerStable == ~ownerViolated
=============================================================================
