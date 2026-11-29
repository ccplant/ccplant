-------------------- MODULE SessionAllocationRequest --------------------
EXTENDS FiniteSets, Naturals, TLC

CONSTANTS Allocators, SessionIDs, None

Statuses == {"pending", "allocating", "assigned", "error", "deleted"}

VARIABLES status, claimers, allocatedSession

vars == <<status, claimers, allocatedSession>>

TypeOK ==
    /\ status \in [SessionIDs -> Statuses]
    /\ claimers \in [SessionIDs -> SUBSET Allocators]
    /\ allocatedSession \in [SessionIDs -> SessionIDs \cup {None}]

Init ==
    /\ status = [s \in SessionIDs |-> "pending"]
    /\ claimers = [s \in SessionIDs |-> {}]
    /\ allocatedSession = [s \in SessionIDs |-> None]

Claim(a, s) ==
    \* The implementation's Kubernetes resourceVersion update is the atomic
    \* boundary. Only pending requests may cross it.
    /\ status[s] = "pending"
    /\ status' = [status EXCEPT ![s] = "allocating"]
    /\ claimers' = [claimers EXCEPT ![s] = @ \cup {a}]
    /\ UNCHANGED allocatedSession

CompleteAssigned(a, s, allocated) ==
    /\ status[s] = "allocating"
    /\ claimers[s] = {a}
    /\ status' = [status EXCEPT ![s] = "assigned"]
    /\ allocatedSession' = [allocatedSession EXCEPT ![s] = allocated]
    /\ UNCHANGED claimers

CompleteError(a, s) ==
    /\ status[s] = "allocating"
    /\ claimers[s] = {a}
    /\ status' = [status EXCEPT ![s] = "error"]
    /\ UNCHANGED <<claimers, allocatedSession>>

DeleteRecoverable(s) ==
    /\ status[s] \in {"pending", "allocating", "error"}
    /\ status' = [status EXCEPT ![s] = "deleted"]
    /\ UNCHANGED <<claimers, allocatedSession>>

DeleteAssigned(s) ==
    /\ status[s] = "assigned"
    /\ status' = [status EXCEPT ![s] = "deleted"]
    /\ UNCHANGED <<claimers, allocatedSession>>

Next ==
    \/ \E a \in Allocators, s \in SessionIDs: Claim(a, s)
    \/ \E a \in Allocators, s \in SessionIDs, allocated \in SessionIDs:
          CompleteAssigned(a, s, allocated)
    \/ \E a \in Allocators, s \in SessionIDs: CompleteError(a, s)
    \/ \E s \in SessionIDs: DeleteRecoverable(s)
    \/ \E s \in SessionIDs: DeleteAssigned(s)

Spec == Init /\ [][Next]_vars

AtMostOneClaimer ==
    \A s \in SessionIDs: Cardinality(claimers[s]) <= 1

AssignedHasAllocatedSession ==
    \A s \in SessionIDs:
        status[s] = "assigned" => allocatedSession[s] \in SessionIDs

UnassignedHasNoAllocatedSession ==
    \A s \in SessionIDs:
        status[s] \in {"pending", "allocating", "error"} =>
            allocatedSession[s] = None

CompletionRequiresClaim ==
    \A s \in SessionIDs:
        status[s] \in {"assigned", "error"} => Cardinality(claimers[s]) = 1

=============================================================================
