-------------------- MODULE LibSQLConnectionLifecycle --------------------
EXTENDS Integers

CONSTANTS PoolCount, MaxOpenPerPool, ServerLimit, AsyncClose

VARIABLES physical, reusable, closing

vars == <<physical, reusable, closing>>
TotalPoolBudget == PoolCount * MaxOpenPerPool
ServerStreams == reusable + closing

Init ==
    /\ physical = 0
    /\ reusable = 0
    /\ closing = 0

OpenPhysical ==
    /\ physical < TotalPoolBudget
    /\ ServerStreams < ServerLimit
    /\ physical' = physical + 1
    /\ reusable' = reusable + 1
    /\ UNCHANGED closing

BeginSynchronousClose ==
    /\ reusable > 0
    /\ reusable' = reusable - 1
    /\ closing' = closing + 1
    /\ UNCHANGED physical

FinishSynchronousClose ==
    /\ closing > 0
    /\ closing' = closing - 1
    /\ UNCHANGED <<physical, reusable>>

ReuseAfterClose ==
    /\ physical > ServerStreams
    /\ ServerStreams < ServerLimit
    /\ reusable' = reusable + 1
    /\ UNCHANGED <<physical, closing>>

RetireStreamlessPhysical ==
    /\ physical > ServerStreams
    /\ physical' = physical - 1
    /\ UNCHANGED <<reusable, closing>>

PlainCRUD == UNCHANGED vars

\* This is the pre-fix ResetSession behavior: close is dispatched in a
\* goroutine and the same physical connection may open a replacement stream
\* before the old stream has released its server permit.
AsynchronousCloseAndReuse ==
    /\ AsyncClose
    /\ reusable > 0
    /\ closing' = closing + 1
    /\ UNCHANGED <<physical, reusable>>

Next ==
    \/ OpenPhysical
    \/ BeginSynchronousClose
    \/ FinishSynchronousClose
    \/ ReuseAfterClose
    \/ RetireStreamlessPhysical
    \/ PlainCRUD
    \/ AsynchronousCloseAndReuse

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ physical \in 0..TotalPoolBudget
    /\ reusable \in 0..ServerLimit
    /\ closing \in 0..ServerLimit

PoolBudget == physical <= TotalPoolBudget
StreamsOwnedByPhysical == ServerStreams <= physical
ServerCapacity == ServerStreams <= ServerLimit

=============================================================================
