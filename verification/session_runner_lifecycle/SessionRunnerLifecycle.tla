-------------------- MODULE SessionRunnerLifecycle --------------------
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS Allocations, None

RunnerStates == {"idle", "claiming", "running", "draining"}
AllocationStates == {"pending", "leased", "claimed", "running", "done"}

VARIABLES runnerState, allocationState, allocationOwner, retired

vars == <<runnerState, allocationState, allocationOwner, retired>>

TypeOK ==
    /\ runnerState \in RunnerStates
    /\ allocationState \in [Allocations -> AllocationStates]
    /\ allocationOwner \in [Allocations -> BOOLEAN]
    /\ retired \in BOOLEAN

Init ==
    /\ runnerState = "idle"
    /\ allocationState = [a \in Allocations |-> "pending"]
    /\ allocationOwner = [a \in Allocations |-> FALSE]
    /\ retired = FALSE

Claim(a) ==
    /\ runnerState = "idle"
    /\ ~retired
    /\ allocationState[a] = "pending"
    /\ runnerState' = "claiming"
    /\ allocationState' = [allocationState EXCEPT ![a] = "leased"]
    /\ allocationOwner' = [allocationOwner EXCEPT ![a] = TRUE]
    /\ UNCHANGED retired

Acknowledge(a) ==
    /\ runnerState = "claiming"
    /\ allocationOwner[a]
    /\ allocationState[a] = "leased"
    /\ runnerState' = "running"
    /\ allocationState' = [allocationState EXCEPT ![a] = "claimed"]
    /\ UNCHANGED <<allocationOwner, retired>>

RuntimeStarted(a) ==
    /\ runnerState = "running"
    /\ allocationOwner[a]
    /\ allocationState[a] = "claimed"
    /\ allocationState' = [allocationState EXCEPT ![a] = "running"]
    /\ UNCHANGED <<runnerState, allocationOwner, retired>>

RequeueBeforeStart(a) ==
    /\ allocationOwner[a]
    /\ allocationState[a] \in {"leased", "claimed"}
    /\ runnerState = IF allocationState[a] = "leased" THEN "claiming" ELSE "running"
    /\ allocationState' = [allocationState EXCEPT ![a] = "pending"]
    /\ allocationOwner' = [allocationOwner EXCEPT ![a] = FALSE]
    \* Requeue and runner fencing are separate durable writes.
    /\ UNCHANGED <<runnerState, retired>>

FenceRecoveredRunner ==
    /\ runnerState \in {"claiming", "running"}
    /\ \A a \in Allocations: ~allocationOwner[a]
    /\ runnerState' = "draining"
    /\ retired' = TRUE
    /\ UNCHANGED <<allocationState, allocationOwner>>

Retire ==
    /\ runnerState = "idle"
    /\ runnerState' = "draining"
    /\ retired' = TRUE
    /\ UNCHANGED <<allocationState, allocationOwner>>

DelayedRegister ==
    /\ retired
    \* CreateRunner conflicts with the durable draining record.
    /\ UNCHANGED vars

Next ==
    \/ \E a \in Allocations: Claim(a)
    \/ \E a \in Allocations: Acknowledge(a)
    \/ \E a \in Allocations: RuntimeStarted(a)
    \/ \E a \in Allocations: RequeueBeforeStart(a)
    \/ FenceRecoveredRunner
    \/ Retire
    \/ DelayedRegister

Spec == Init /\ [][Next]_vars

AtMostOneOwned == Cardinality({a \in Allocations: allocationOwner[a]}) <= 1

DrainingOwnsNothing == runnerState = "draining" =>
    \A a \in Allocations: ~allocationOwner[a]

RetirementIsMonotonic == retired => runnerState = "draining"

OwnedStateMatchesRunner ==
    (\E a \in Allocations: allocationOwner[a]) =>
        runnerState \in {"claiming", "running"}

=============================================================================
