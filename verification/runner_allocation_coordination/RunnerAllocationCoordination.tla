-------------------- MODULE RunnerAllocationCoordination --------------------
EXTENDS Naturals, TLC

CONSTANTS Runners, LeaseIDs, None, MaxGeneration, Broken

AllocationStates == {"pending", "leased", "claimed", "running"}
RunnerStates == {"idle", "claiming", "running", "draining"}

VARIABLES allocationState, runnerState, owner, leaseID, generation,
          capturedOwner, capturedGeneration, recoveryCaptured,
          ackGapRepairable, staleAckAccepted, staleRecoveryApplied

vars == <<allocationState, runnerState, owner, leaseID, generation,
          capturedOwner, capturedGeneration, recoveryCaptured,
          ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

TypeOK ==
    /\ allocationState \in AllocationStates
    /\ runnerState \in [Runners -> RunnerStates]
    /\ owner \in Runners \cup {None}
    /\ leaseID \in LeaseIDs \cup {None}
    /\ generation \in 1..MaxGeneration
    /\ capturedOwner \in Runners \cup {None}
    /\ capturedGeneration \in 0..MaxGeneration
    /\ recoveryCaptured \in BOOLEAN
    /\ ackGapRepairable \in BOOLEAN
    /\ staleAckAccepted \in BOOLEAN
    /\ staleRecoveryApplied \in BOOLEAN

Init ==
    /\ allocationState = "pending"
    /\ runnerState = [r \in Runners |-> "idle"]
    /\ owner = None
    /\ leaseID = None
    /\ generation = 1
    /\ capturedOwner = None
    /\ capturedGeneration = 0
    /\ recoveryCaptured = FALSE
    /\ ackGapRepairable = FALSE
    /\ staleAckAccepted = FALSE
    /\ staleRecoveryApplied = FALSE

ReserveRunner(r) ==
    /\ allocationState = "pending"
    /\ IF Broken = "runner-cas" THEN TRUE ELSE runnerState[r] = "idle"
    /\ runnerState' = [runnerState EXCEPT ![r] = "claiming"]
    /\ UNCHANGED <<allocationState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

AbortReservation(r) ==
    /\ allocationState = "pending"
    /\ runnerState[r] = "claiming"
    /\ owner = None
    /\ runnerState' = [runnerState EXCEPT ![r] = "idle"]
    /\ UNCHANGED <<allocationState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

CommitClaim(r, l) ==
    /\ allocationState = "pending"
    /\ runnerState[r] = "claiming"
    /\ allocationState' = "leased"
    /\ owner' = r
    /\ leaseID' = l
    /\ ackGapRepairable' = FALSE
    /\ UNCHANGED <<runnerState, generation, capturedOwner,
                    capturedGeneration, recoveryCaptured, staleAckAccepted,
                    staleRecoveryApplied>>

Acknowledge(r, l) ==
    /\ allocationState = "leased"
    /\ owner = r
    /\ IF Broken = "stale-ack" THEN l \in LeaseIDs ELSE leaseID = l
    /\ allocationState' = "claimed"
    /\ ackGapRepairable' = (Broken # "no-ack-retry")
    /\ staleAckAccepted' = (staleAckAccepted \/ leaseID # l)
    /\ UNCHANGED <<runnerState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    staleRecoveryApplied>>

FinishAcknowledge(r, l) ==
    /\ allocationState \in {"claimed", "running"}
    /\ owner = r
    /\ leaseID = l
    /\ ackGapRepairable
    /\ runnerState[r] = "claiming"
    /\ runnerState' = [runnerState EXCEPT ![r] = "running"]
    /\ ackGapRepairable' = FALSE
    /\ UNCHANGED <<allocationState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    staleAckAccepted, staleRecoveryApplied>>

RuntimeStarted ==
    /\ allocationState \in {"leased", "claimed"}
    /\ allocationState' = "running"
    /\ UNCHANGED <<runnerState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

CaptureMissingRecovery ==
    /\ allocationState = "claimed"
    /\ recoveryCaptured' = TRUE
    /\ capturedOwner' = owner
    /\ capturedGeneration' = generation
    /\ UNCHANGED <<allocationState, runnerState, owner, leaseID, generation,
                    ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

RequeueMissing ==
    /\ recoveryCaptured
    /\ allocationState = "claimed"
    /\ owner = capturedOwner
    /\ IF Broken = "stale-recovery" THEN TRUE ELSE generation = capturedGeneration
    /\ generation < MaxGeneration
    /\ allocationState' = "pending"
    /\ owner' = None
    /\ leaseID' = None
    /\ generation' = generation + 1
    /\ ackGapRepairable' = FALSE
    /\ staleRecoveryApplied' = (staleRecoveryApplied \/ generation # capturedGeneration)
    /\ UNCHANGED <<runnerState, capturedOwner, capturedGeneration,
                    recoveryCaptured, staleAckAccepted>>

Retire(r) ==
    /\ runnerState[r] = "idle"
    /\ runnerState' = [runnerState EXCEPT ![r] = "draining"]
    /\ UNCHANGED <<allocationState, owner, leaseID, generation,
                    capturedOwner, capturedGeneration, recoveryCaptured,
                    ackGapRepairable, staleAckAccepted, staleRecoveryApplied>>

Next ==
    \/ \E r \in Runners: ReserveRunner(r)
    \/ \E r \in Runners: AbortReservation(r)
    \/ \E r \in Runners, l \in LeaseIDs: CommitClaim(r, l)
    \/ \E r \in Runners, l \in LeaseIDs: Acknowledge(r, l)
    \/ \E r \in Runners, l \in LeaseIDs: FinishAcknowledge(r, l)
    \/ RuntimeStarted
    \/ CaptureMissingRecovery
    \/ RequeueMissing
    \/ \E r \in Runners: Retire(r)

Spec == Init /\ [][Next]_vars

PendingHasNoOwner == allocationState = "pending" => owner = None /\ leaseID = None
ActiveOwnerIsFenced == allocationState \in {"leased", "claimed", "running"} =>
    owner \in Runners /\ leaseID \in LeaseIDs /\ runnerState[owner] \in {"claiming", "running"}
DrainingNeverOwns == \A r \in Runners: runnerState[r] = "draining" => owner # r
AckCommitIsRetryable ==
    allocationState = "claimed" /\ runnerState[owner] = "claiming" => ackGapRepairable
StaleAckRejected == ~staleAckAccepted
RecoveryIsGenerationFenced == ~staleRecoveryApplied

=============================================================================
