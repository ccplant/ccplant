-------------------- MODULE SessionRunnerAllocation --------------------
EXTENDS Naturals, TLC

CONSTANTS Runners, LeaseIDs, None, MaxGeneration

Statuses == {"pending", "leased", "claimed", "running"}

VARIABLES status, owner, leaseID, generation, startedGeneration,
          recoveryCaptured, recoveryRunner, recoveryGeneration,
          recoveryAppliedGeneration, recoveryFenceViolated

vars == <<status, owner, leaseID, generation, startedGeneration,
          recoveryCaptured, recoveryRunner, recoveryGeneration,
          recoveryAppliedGeneration, recoveryFenceViolated>>

TypeOK ==
    /\ status \in Statuses
    /\ owner \in Runners \cup {None}
    /\ leaseID \in LeaseIDs \cup {None}
    /\ generation \in 1..MaxGeneration
    /\ startedGeneration \in 0..MaxGeneration
    /\ recoveryCaptured \in BOOLEAN
    /\ recoveryRunner \in Runners \cup {None}
    /\ recoveryGeneration \in 0..MaxGeneration
    /\ recoveryAppliedGeneration \in 0..MaxGeneration
    /\ recoveryFenceViolated \in BOOLEAN

Init ==
    /\ status = "pending"
    /\ owner = None
    /\ leaseID = None
    /\ generation = 1
    /\ startedGeneration = 0
    /\ recoveryCaptured = FALSE
    /\ recoveryRunner = None
    /\ recoveryGeneration = 0
    /\ recoveryAppliedGeneration = 0
    /\ recoveryFenceViolated = FALSE

Claim(r, l) ==
    /\ status = "pending"
    /\ status' = "leased"
    /\ owner' = r
    /\ leaseID' = l
    /\ UNCHANGED <<generation, startedGeneration, recoveryCaptured,
                    recoveryRunner, recoveryGeneration,
                    recoveryAppliedGeneration, recoveryFenceViolated>>

Acknowledge(r, l, g) ==
    /\ g = generation
    /\ status = "leased"
    /\ owner = r
    /\ leaseID = l
    /\ status' = "claimed"
    /\ UNCHANGED <<owner, leaseID, generation, startedGeneration,
                    recoveryCaptured, recoveryRunner, recoveryGeneration,
                    recoveryAppliedGeneration, recoveryFenceViolated>>

MarkStarted(g) ==
    /\ g = generation
    /\ status \in {"leased", "claimed", "running"}
    /\ status' = "running"
    /\ startedGeneration' = g
    /\ UNCHANGED <<owner, leaseID, generation, recoveryCaptured,
                    recoveryRunner, recoveryGeneration,
                    recoveryAppliedGeneration, recoveryFenceViolated>>

CaptureRecovery ==
    /\ status \in {"leased", "claimed"}
    /\ recoveryCaptured' = TRUE
    /\ recoveryRunner' = owner
    /\ recoveryGeneration' = generation
    /\ UNCHANGED <<status, owner, leaseID, generation, startedGeneration,
                    recoveryAppliedGeneration, recoveryFenceViolated>>

RequeueCapturedRecovery ==
    /\ recoveryCaptured
    /\ status \in {"leased", "claimed"}
    /\ owner = recoveryRunner
    \* This generation comparison is the implementation's stale-operation fence.
    /\ generation = recoveryGeneration
    /\ generation < MaxGeneration
    /\ status' = "pending"
    /\ owner' = None
    /\ leaseID' = None
    /\ generation' = generation + 1
    /\ recoveryAppliedGeneration' = generation
    /\ recoveryFenceViolated' = recoveryFenceViolated \/
                                  generation # recoveryGeneration
    /\ UNCHANGED <<startedGeneration, recoveryCaptured, recoveryRunner,
                    recoveryGeneration>>

FailLease(r, l, g) ==
    /\ g = generation
    /\ status = "leased"
    /\ owner = r
    /\ leaseID = l
    /\ generation < MaxGeneration
    /\ status' = "pending"
    /\ owner' = None
    /\ leaseID' = None
    /\ generation' = generation + 1
    /\ UNCHANGED <<startedGeneration, recoveryCaptured, recoveryRunner,
                    recoveryGeneration, recoveryAppliedGeneration>>
    /\ UNCHANGED recoveryFenceViolated

ReclaimExpired(r, l) ==
    /\ status = "leased"
    /\ generation < MaxGeneration
    /\ status' = "leased"
    /\ owner' = r
    /\ leaseID' = l
    /\ generation' = generation + 1
    /\ UNCHANGED <<startedGeneration, recoveryCaptured, recoveryRunner,
                    recoveryGeneration, recoveryAppliedGeneration>>
    /\ UNCHANGED recoveryFenceViolated

Next ==
    \/ \E r \in Runners, l \in LeaseIDs: Claim(r, l)
    \/ \E r \in Runners, l \in LeaseIDs, g \in 1..MaxGeneration: Acknowledge(r, l, g)
    \/ \E g \in 1..MaxGeneration: MarkStarted(g)
    \/ CaptureRecovery
    \/ RequeueCapturedRecovery
    \/ \E r \in Runners, l \in LeaseIDs, g \in 1..MaxGeneration: FailLease(r, l, g)
    \/ \E r \in Runners, l \in LeaseIDs: ReclaimExpired(r, l)

Spec == Init /\ [][Next]_vars

PendingHasNoLease ==
    status = "pending" => owner = None /\ leaseID = None

ActiveHasLease ==
    status \in {"leased", "claimed", "running"} =>
        owner \in Runners /\ leaseID \in LeaseIDs

StartedGenerationIsCurrent ==
    status = "running" => startedGeneration = generation

CapturedRecoveryIsGenerationFenced ==
    ~recoveryFenceViolated

=============================================================================
