-------------------- MODULE LibSQLConnectionLifecycle --------------------
EXTENDS Integers

CONSTANTS PoolCount, MaxOpenPerPool, ServerLimit, AsyncClose

VARIABLES physical, serverConnections, closing

vars == <<physical, serverConnections, closing>>
TotalPoolBudget == PoolCount * MaxOpenPerPool

Init ==
    /\ physical = 0
    /\ serverConnections = 0
    /\ closing = 0

OpenPhysical ==
    /\ physical < TotalPoolBudget
    /\ serverConnections < ServerLimit
    /\ physical' = physical + 1
    /\ serverConnections' = serverConnections + 1
    /\ UNCHANGED closing

CloseSynchronously ==
    /\ physical > 0
    /\ physical' = physical - 1
    /\ serverConnections' = serverConnections - 1
    /\ UNCHANGED closing

ReuseOrCRUD == UNCHANGED vars

\* Mutation: database/sql reuses a pool slot before the native disconnect has
\* released its server-side connection. The replacement consumes a second
\* server permit while one physical pool slot owns both.
AsynchronousCloseAndOpen ==
    /\ AsyncClose
    /\ physical > 0
    /\ serverConnections < ServerLimit
    /\ serverConnections' = serverConnections + 1
    /\ closing' = closing + 1
    /\ UNCHANGED physical

FinishAsynchronousClose ==
    /\ closing > 0
    /\ closing' = closing - 1
    /\ serverConnections' = serverConnections - 1
    /\ UNCHANGED physical

Next ==
    \/ OpenPhysical
    \/ CloseSynchronously
    \/ ReuseOrCRUD
    \/ AsynchronousCloseAndOpen
    \/ FinishAsynchronousClose

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ physical \in 0..TotalPoolBudget
    /\ serverConnections \in 0..ServerLimit
    /\ closing \in 0..ServerLimit

PoolBudget == physical <= TotalPoolBudget
ConnectionsOwnedByPhysical == serverConnections <= physical
ServerCapacity == serverConnections <= ServerLimit

=============================================================================
