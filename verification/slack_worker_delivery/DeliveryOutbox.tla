------------------------- MODULE DeliveryOutbox -------------------------
EXTENDS Naturals, TLC

CONSTANT Broken

Workers == {"worker-a", "worker-b"}
NoOwner == "none"
Statuses == {"absent", "pending", "leased", "delivered"}
EventTypes == {"none", "queued", "claimed", "retry_scheduled", "delivered"}

VARIABLES status, recordCount, owner, generation, leaseActive, heldGeneration,
          effectCount, effectWithoutLease, completedOwner, completedGeneration,
          eventCount, eventTableCount, lastEvent, lastEventStatus

vars == <<status, recordCount, owner, generation, leaseActive, heldGeneration,
          effectCount, effectWithoutLease, completedOwner, completedGeneration,
          eventCount, eventTableCount, lastEvent, lastEventStatus>>

TypeOK ==
    /\ status \in Statuses
    /\ recordCount \in 0..2
    /\ owner \in Workers \cup {NoOwner}
    /\ generation \in 0..3
    /\ leaseActive \in BOOLEAN
    /\ heldGeneration \in [Workers -> 0..3]
    /\ effectCount \in 0..3
    /\ effectWithoutLease \in BOOLEAN
    /\ completedOwner \in Workers \cup {NoOwner}
    /\ completedGeneration \in 0..3
    /\ eventCount \in 0..8
    /\ eventTableCount \in 0..8
    /\ lastEvent \in EventTypes
    /\ lastEventStatus \in Statuses

Init ==
    /\ status = "absent"
    /\ recordCount = 0
    /\ owner = NoOwner
    /\ generation = 0
    /\ leaseActive = FALSE
    /\ heldGeneration = [w \in Workers |-> 0]
    /\ effectCount = 0
    /\ effectWithoutLease = FALSE
    /\ completedOwner = NoOwner
    /\ completedGeneration = 0
    /\ eventCount = 0
    /\ eventTableCount = 0
    /\ lastEvent = "none"
    /\ lastEventStatus = "absent"

Enqueue ==
    /\ status \in {"absent", "pending", "leased", "delivered"}
    /\ IF status = "absent"
          THEN /\ status' = "pending"
               /\ recordCount' = 1
               /\ eventCount' = 1
               /\ eventTableCount' = IF Broken = "journal-without-event-row" THEN 0 ELSE 1
               /\ lastEvent' = "queued"
               /\ lastEventStatus' = "pending"
          ELSE /\ status' = status
               /\ recordCount' = IF Broken = "duplicate-enqueue" THEN 2 ELSE recordCount
               /\ UNCHANGED <<eventCount, eventTableCount, lastEvent, lastEventStatus>>
    /\ UNCHANGED <<owner, generation, leaseActive, heldGeneration,
                    effectCount, effectWithoutLease, completedOwner, completedGeneration>>

Claim(w) ==
    /\ w \in Workers
    /\ status = "pending" \/ (status = "leased" /\ ~leaseActive)
    /\ generation < 3
    /\ eventCount < 8
    /\ status' = "leased"
    /\ owner' = IF Broken = "lease-without-owner" THEN NoOwner ELSE w
    /\ generation' = generation + 1
    /\ leaseActive' = TRUE
    /\ heldGeneration' = [heldGeneration EXCEPT ![w] = generation']
    /\ IF Broken = "state-without-journal"
          THEN /\ UNCHANGED <<eventCount, eventTableCount, lastEvent, lastEventStatus>>
          ELSE /\ eventCount' = eventCount + 1
               /\ eventTableCount' = eventTableCount + 1
               /\ lastEvent' = "claimed"
               /\ lastEventStatus' = "leased"
    /\ UNCHANGED <<recordCount, effectCount, effectWithoutLease,
                    completedOwner, completedGeneration>>

Expire ==
    /\ status = "leased"
    /\ leaseActive
    /\ leaseActive' = FALSE
    /\ UNCHANGED <<status, recordCount, owner, generation, heldGeneration,
                    effectCount, effectWithoutLease, completedOwner, completedGeneration,
                    eventCount, eventTableCount, lastEvent, lastEventStatus>>

Deliver(w) ==
    /\ w \in Workers
    /\ effectCount < 3
    /\ IF Broken = "effect-before-claim"
          THEN TRUE
          ELSE /\ status = "leased"
               /\ leaseActive
               /\ owner = w
               /\ heldGeneration[w] = generation
    /\ effectCount' = effectCount + 1
    /\ effectWithoutLease' = (effectWithoutLease \/
         ~(status = "leased" /\ leaseActive /\ owner = w /\ heldGeneration[w] = generation))
    /\ UNCHANGED <<status, recordCount, owner, generation, leaseActive,
                    heldGeneration, completedOwner, completedGeneration,
                    eventCount, eventTableCount, lastEvent, lastEventStatus>>

Complete(w) ==
    /\ w \in Workers
    /\ eventCount < 8
    /\ IF Broken = "ack-before-effect"
          THEN /\ status = "leased"
               /\ leaseActive
               /\ owner = w
               /\ heldGeneration[w] = generation
          ELSE IF Broken = "stale-complete"
          THEN /\ status = "leased"
               /\ heldGeneration[w] > 0
               /\ heldGeneration[w] < generation
               /\ effectCount > 0
          ELSE /\ status = "leased"
               /\ leaseActive
               /\ owner = w
               /\ heldGeneration[w] = generation
               /\ effectCount > 0
    /\ status' = "delivered"
    /\ leaseActive' = FALSE
    /\ completedOwner' = w
    /\ completedGeneration' = heldGeneration[w]
    /\ eventCount' = eventCount + 1
    /\ eventTableCount' = eventTableCount + 1
    /\ lastEvent' = "delivered"
    /\ lastEventStatus' = "delivered"
    /\ UNCHANGED <<recordCount, owner, generation, heldGeneration,
                    effectCount, effectWithoutLease>>

Retry(w) ==
    /\ status = "leased"
    /\ leaseActive
    /\ owner = w
    /\ heldGeneration[w] = generation
    /\ eventCount < 8
    /\ status' = "pending"
    /\ owner' = NoOwner
    /\ leaseActive' = FALSE
    /\ eventCount' = eventCount + 1
    /\ eventTableCount' = eventTableCount + 1
    /\ lastEvent' = "retry_scheduled"
    /\ lastEventStatus' = "pending"
    /\ UNCHANGED <<recordCount, generation, heldGeneration, effectCount,
                    effectWithoutLease, completedOwner, completedGeneration>>

Next ==
    \/ Enqueue
    \/ \E w \in Workers : Claim(w)
    \/ Expire
    \/ \E w \in Workers : Deliver(w)
    \/ \E w \in Workers : Complete(w)
    \/ \E w \in Workers : Retry(w)

Spec == Init /\ [][Next]_vars

OneRecordPerIdempotencyKey == recordCount <= 1
LeaseHasCurrentOwner == status = "leased" /\ leaseActive => owner \in Workers /\ heldGeneration[owner] = generation
EffectsRequireCurrentLease == ~effectWithoutLease
DeliveredAfterEffect == status = "delivered" => effectCount > 0
CompletionUsesCurrentGeneration == status = "delivered" => completedOwner = owner /\ completedGeneration = generation
EventJournalMatchesState ==
    /\ (status = "absent" => eventCount = 0 /\ lastEvent = "none" /\ lastEventStatus = "absent")
    /\ (status = "pending" => eventCount > 0 /\ lastEvent \in {"queued", "retry_scheduled"} /\ lastEventStatus = "pending")
    /\ (status = "leased" => eventCount > 0 /\ lastEvent = "claimed" /\ lastEventStatus = "leased")
    /\ (status = "delivered" => eventCount > 0 /\ lastEvent = "delivered" /\ lastEventStatus = "delivered")
EventProjectionIsComplete == eventTableCount = eventCount

=============================================================================
