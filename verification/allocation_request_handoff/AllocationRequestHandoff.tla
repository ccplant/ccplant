-------------------- MODULE AllocationRequestHandoff --------------------
EXTENDS Naturals, TLC

CONSTANT Mutation
Workers == {"w1", "w2"}
ReqStates == {"pending", "claimed", "assigned", "error"}
AllocStates == {"absent", "pending", "leased"}

VARIABLES reqState, reqGeneration, owner, allocState, allocGeneration, targetOwner,
          createsThisGeneration, claimedEver

vars == <<reqState, reqGeneration, owner, allocState, allocGeneration, targetOwner,
          createsThisGeneration, claimedEver>>

Init == /\ reqState = "pending"
        /\ reqGeneration = 1
        /\ owner = "none"
        /\ allocState = "absent"
        /\ allocGeneration = 0
        /\ targetOwner = "none"
        /\ createsThisGeneration = 0
        /\ claimedEver = FALSE

Claim(w) == /\ reqState = "pending"
            /\ reqState' = "claimed"
            /\ owner' = w
            /\ UNCHANGED <<reqGeneration, allocState, allocGeneration, targetOwner,
                            createsThisGeneration, claimedEver>>

CreateAllocation(w) ==
  /\ IF Mutation = "duplicate-create" THEN reqState \in {"claimed", "assigned"}
     ELSE reqState = "claimed"
  /\ IF Mutation = "owner-fence" THEN TRUE ELSE owner = w
  /\ IF Mutation = "duplicate-create" THEN TRUE ELSE allocState = "absent"
  /\ reqState' = "assigned"
  /\ allocState' = "pending"
  /\ allocGeneration' = reqGeneration
  /\ targetOwner' = w
  /\ createsThisGeneration' = createsThisGeneration + 1
  /\ UNCHANGED <<reqGeneration, owner, claimedEver>>

EarlyTerminal ==
  /\ Mutation = "early-terminal"
  /\ reqState = "claimed"
  /\ reqState' = "assigned"
  /\ UNCHANGED <<reqGeneration, owner, allocState, allocGeneration, targetOwner,
                  createsThisGeneration, claimedEver>>

CreationFailure(w) ==
  /\ reqState = "claimed"
  /\ owner = w
  /\ reqState' = "error"
  /\ UNCHANGED <<reqGeneration, owner, allocState, allocGeneration, targetOwner,
                  createsThisGeneration, claimedEver>>

PartialFailure(w) ==
  /\ reqState = "claimed"
  /\ owner = w
  /\ allocState = "absent"
  /\ reqState' = "error"
  /\ allocState' = "pending"
  /\ allocGeneration' = reqGeneration
  /\ targetOwner' = w
  /\ createsThisGeneration' = createsThisGeneration + 1
  /\ UNCHANGED <<reqGeneration, owner, claimedEver>>

ClaimAllocation ==
  /\ allocState = "pending"
  /\ allocState' = "leased"
  /\ claimedEver' = TRUE
  /\ UNCHANGED <<reqState, reqGeneration, owner, allocGeneration, targetOwner,
                  createsThisGeneration>>

Rollback ==
  /\ reqState = "error"
  /\ IF Mutation = "delete-claimed" THEN allocState \in {"pending", "leased"}
     ELSE allocState = "pending"
  /\ allocState' = "absent"
  /\ allocGeneration' = 0
  /\ targetOwner' = "none"
  /\ UNCHANGED <<reqState, reqGeneration, owner,
                  createsThisGeneration, claimedEver>>

Retry ==
  /\ reqState = "error"
  /\ IF Mutation = "retry-before-rollback" THEN TRUE ELSE allocState = "absent"
  /\ reqState' = "pending"
  /\ reqGeneration' = reqGeneration + 1
  /\ owner' = "none"
  /\ createsThisGeneration' = 0
  /\ UNCHANGED <<allocState, allocGeneration, targetOwner, claimedEver>>

Next == \/ \E w \in Workers: Claim(w)
        \/ \E w \in Workers: CreateAllocation(w)
        \/ EarlyTerminal
        \/ \E w \in Workers: CreationFailure(w)
        \/ \E w \in Workers: PartialFailure(w)
        \/ ClaimAllocation
        \/ Rollback
        \/ Retry

Spec == Init /\ [][Next]_vars
GenerationBound == reqGeneration <= 2

TypeOK == /\ reqState \in ReqStates
          /\ reqGeneration \in Nat \ {0}
          /\ owner \in Workers \cup {"none"}
          /\ allocState \in AllocStates

ExclusiveClaim == reqState = "claimed" => owner \in Workers
TargetOwnedByClaimer == reqState = "assigned" => targetOwner = owner
AssignedHasAllocation == reqState = "assigned" => allocState \in {"pending", "leased"}
GenerationAligned == allocState # "absent" => allocGeneration = reqGeneration
AtMostOneTarget == createsThisGeneration <= 1
ClaimedSurvivesRollback == claimedEver => allocState # "absent"

=============================================================================
