--------------------- MODULE SlackDMRelayRecovery ---------------------
EXTENDS Naturals, FiniteSets, TLC

CONSTANT Broken

Events == 1..2
Threads == {"attached-thread", "incoming-message"}
NoThread == "none"

VARIABLES cursor, durable, failed, nextObserved, blockedByFailedEver,
          attachmentCount, incomingIsDM, routed, routedThread,
          wrongThreadEver, ambiguousRouteEver, nonDMRouteEver

vars == <<cursor, durable, failed, nextObserved, blockedByFailedEver,
          attachmentCount, incomingIsDM, routed, routedThread,
          wrongThreadEver, ambiguousRouteEver, nonDMRouteEver>>

TypeOK ==
    /\ cursor \in 0..2
    /\ durable \subseteq Events
    /\ failed \subseteq durable
    /\ nextObserved \in BOOLEAN
    /\ blockedByFailedEver \in BOOLEAN
    /\ attachmentCount \in 0..2
    /\ incomingIsDM \in BOOLEAN
    /\ routed \in BOOLEAN
    /\ routedThread \in Threads \cup {NoThread}
    /\ wrongThreadEver \in BOOLEAN
    /\ ambiguousRouteEver \in BOOLEAN
    /\ nonDMRouteEver \in BOOLEAN

Init ==
    /\ cursor = 0
    /\ durable = {}
    /\ failed = {}
    /\ nextObserved = FALSE
    /\ blockedByFailedEver = FALSE
    /\ attachmentCount = 0
    /\ incomingIsDM = TRUE
    /\ routed = FALSE
    /\ routedThread = NoThread
    /\ wrongThreadEver = FALSE
    /\ ambiguousRouteEver = FALSE
    /\ nonDMRouteEver = FALSE

ObserveNext ==
    /\ cursor < 2
    /\ nextObserved' = TRUE
    /\ UNCHANGED <<cursor, durable, failed, blockedByFailedEver,
                    attachmentCount, incomingIsDM, routed, routedThread,
                    wrongThreadEver, ambiguousRouteEver, nonDMRouteEver>>

DurableHandoff ==
    /\ nextObserved
    /\ cursor < 2
    /\ LET event == cursor + 1 IN
       IF Broken = "failed-blocks-handoff" /\ failed # {}
       THEN /\ blockedByFailedEver' = TRUE
            /\ nextObserved' = FALSE
            /\ UNCHANGED <<cursor, durable>>
       ELSE /\ cursor' = event
            /\ durable' = IF Broken = "cursor-before-enqueue" THEN durable ELSE durable \cup {event}
            /\ blockedByFailedEver' = blockedByFailedEver
            /\ nextObserved' = FALSE
    /\ UNCHANGED <<failed, attachmentCount, incomingIsDM, routed, routedThread,
                    wrongThreadEver, ambiguousRouteEver, nonDMRouteEver>>

FailDelivery(event) ==
    /\ event \in durable
    /\ failed' = failed \cup {event}
    /\ UNCHANGED <<cursor, durable, nextObserved, blockedByFailedEver,
                    attachmentCount, incomingIsDM, routed, routedThread,
                    wrongThreadEver, ambiguousRouteEver, nonDMRouteEver>>

ConfigureIngress(count, isDM) ==
    /\ count \in 0..2
    /\ isDM \in BOOLEAN
    /\ attachmentCount' = count
    /\ incomingIsDM' = isDM
    /\ routed' = FALSE
    /\ routedThread' = NoThread
    /\ UNCHANGED <<cursor, durable, failed, nextObserved, blockedByFailedEver,
                    wrongThreadEver, ambiguousRouteEver, nonDMRouteEver>>

RouteTopLevel ==
    /\ ~routed
    /\ IF Broken = "ambiguous-dm-route"
          THEN attachmentCount \in 1..2 /\ incomingIsDM
          ELSE IF Broken = "non-dm-top-level-route"
          THEN attachmentCount = 1
          ELSE attachmentCount = 1 /\ incomingIsDM
    /\ routed' = TRUE
    /\ routedThread' = IF Broken = "top-level-current-ts" THEN "incoming-message" ELSE "attached-thread"
    /\ wrongThreadEver' = (wrongThreadEver \/ routedThread' # "attached-thread")
    /\ ambiguousRouteEver' = (ambiguousRouteEver \/ attachmentCount # 1)
    /\ nonDMRouteEver' = (nonDMRouteEver \/ ~incomingIsDM)
    /\ UNCHANGED <<cursor, durable, failed, nextObserved, blockedByFailedEver,
                    attachmentCount, incomingIsDM>>

Next ==
    \/ ObserveNext
    \/ DurableHandoff
    \/ \E event \in Events : FailDelivery(event)
    \/ \E count \in 0..2, isDM \in BOOLEAN : ConfigureIngress(count, isDM)
    \/ RouteTopLevel

Spec == Init /\ [][Next]_vars

DurablePrefix == \A event \in 1..cursor : event \in durable
FailureDoesNotBlockLaterHandoff == ~blockedByFailedEver
DMUsesPersistedThread == ~wrongThreadEver
AmbiguousDMFailsClosed == ~ambiguousRouteEver
OnlyDMTopLevelRoutes == ~nonDMRouteEver

=============================================================================
