---------------------- MODULE SlackWorkerDelivery ----------------------
EXTENDS Naturals, FiniteSets, TLC

CONSTANT Broken

Workers == {"worker-a", "worker-b"}
Sessions == {"slack-session", "ordinary-session"}
SlackSession == "slack-session"
Actions == {"events:read", "lease:renew", "cursor:ack", "delivery:fail", "session:delete"}
AllowedActions == {"events:read", "lease:renew", "cursor:ack", "delivery:fail"}
Events == 1..2
Versions == 0..3
Generations == 0..2
NoSession == "none"
NoEvent == 0

VARIABLES phase, transport, owners, leaseActive, generation,
          capabilityVersion, capSession, capGeneration, capValid,
          heldVersion, staleVersion, selectedEvent, postedEvent,
          cursor, cursorHighWater, postCount,
          unauthorizedReadEver, stalePostEver, staleAckEver,
          ackWithoutPostEver, nonContiguousAckEver, terminalEarlyEver

vars == <<phase, transport, owners, leaseActive, generation,
          capabilityVersion, capSession, capGeneration, capValid,
          heldVersion, staleVersion, selectedEvent, postedEvent,
          cursor, cursorHighWater, postCount,
          unauthorizedReadEver, stalePostEver, staleAckEver,
          ackWithoutPostEver, nonContiguousAckEver, terminalEarlyEver>>

TypeOK ==
    /\ phase \in {"pending", "active", "terminal"}
    /\ transport \in {"none", "worker", "legacy", "both"}
    /\ owners \subseteq Workers
    /\ leaseActive \in BOOLEAN
    /\ generation \in Generations
    /\ capabilityVersion \in Versions
    /\ capSession \in [Workers -> Sessions \cup {NoSession}]
    /\ capGeneration \in [Workers -> Generations]
    /\ capValid \in [Workers -> BOOLEAN]
    /\ heldVersion \in [Workers -> Versions]
    /\ staleVersion \in [Workers -> Versions]
    /\ selectedEvent \in [Workers -> Events \cup {NoEvent}]
    /\ postedEvent \in [Workers -> Events \cup {NoEvent}]
    /\ cursor \in 0..2
    /\ cursorHighWater \in 0..2
    /\ postCount \in [Events -> 0..2]
    /\ unauthorizedReadEver \in BOOLEAN
    /\ stalePostEver \in BOOLEAN
    /\ staleAckEver \in BOOLEAN
    /\ ackWithoutPostEver \in BOOLEAN
    /\ nonContiguousAckEver \in BOOLEAN
    /\ terminalEarlyEver \in BOOLEAN

Init ==
    /\ phase = "pending"
    /\ transport = "none"
    /\ owners = {}
    /\ leaseActive = FALSE
    /\ generation = 0
    /\ capabilityVersion = 0
    /\ capSession = [w \in Workers |-> NoSession]
    /\ capGeneration = [w \in Workers |-> 0]
    /\ capValid = [w \in Workers |-> FALSE]
    /\ heldVersion = [w \in Workers |-> 0]
    /\ staleVersion = [w \in Workers |-> 0]
    /\ selectedEvent = [w \in Workers |-> NoEvent]
    /\ postedEvent = [w \in Workers |-> NoEvent]
    /\ cursor = 0
    /\ cursorHighWater = 0
    /\ postCount = [e \in Events |-> 0]
    /\ unauthorizedReadEver = FALSE
    /\ stalePostEver = FALSE
    /\ staleAckEver = FALSE
    /\ ackWithoutPostEver = FALSE
    /\ nonContiguousAckEver = FALSE
    /\ terminalEarlyEver = FALSE

Activate ==
    /\ phase = "pending"
    /\ phase' = "active"
    /\ transport' = IF Broken = "dual-transport" THEN "both" ELSE "worker"
    /\ UNCHANGED <<owners, leaseActive, generation, capabilityVersion,
                    capSession, capGeneration, capValid, heldVersion,
                    staleVersion, selectedEvent, postedEvent, cursor,
                    cursorHighWater, postCount, unauthorizedReadEver,
                    stalePostEver, staleAckEver, ackWithoutPostEver,
                    nonContiguousAckEver, terminalEarlyEver>>

Claim(w) ==
    /\ IF Broken = "claim-before-active"
          THEN phase \in {"pending", "active"}
          ELSE phase = "active"
    /\ IF Broken = "nonexclusive-claim"
          THEN w \notin owners
          ELSE owners = {}
    /\ generation < 2
    /\ capabilityVersion < 3
    /\ owners' = IF Broken = "nonexclusive-claim" THEN owners \cup {w} ELSE {w}
    /\ leaseActive' = TRUE
    /\ generation' = generation + 1
    /\ capabilityVersion' = capabilityVersion + 1
    /\ capSession' = [capSession EXCEPT ![w] = SlackSession]
    /\ capGeneration' = [capGeneration EXCEPT ![w] = generation']
    /\ capValid' = [capValid EXCEPT ![w] = TRUE]
    /\ heldVersion' = [heldVersion EXCEPT ![w] = capabilityVersion']
    /\ selectedEvent' = [selectedEvent EXCEPT ![w] = NoEvent]
    /\ postedEvent' = [postedEvent EXCEPT ![w] = NoEvent]
    /\ UNCHANGED <<phase, transport, staleVersion, cursor,
                    cursorHighWater, postCount, unauthorizedReadEver,
                    stalePostEver, staleAckEver, ackWithoutPostEver,
                    nonContiguousAckEver, terminalEarlyEver>>

CorrectGate(w, session, action, version) ==
    /\ phase = "active"
    /\ transport = "worker"
    /\ leaseActive
    /\ owners = {w}
    /\ capValid[w]
    /\ capSession[w] = session
    /\ session = SlackSession
    /\ capGeneration[w] = generation
    /\ action \in AllowedActions
    /\ version = heldVersion[w]
    /\ version = capabilityVersion

LocalStaleGate(w, session, action, version) ==
    /\ capValid[w]
    /\ capSession[w] = session
    /\ action \in AllowedActions
    /\ version = heldVersion[w]

RotatedGate(w, session, action, version) ==
    /\ phase = "active"
    /\ transport = "worker"
    /\ leaseActive
    /\ owners = {w}
    /\ capValid[w]
    /\ capSession[w] = session
    /\ session = SlackSession
    /\ capGeneration[w] = generation
    /\ action \in AllowedActions
    /\ version = staleVersion[w]

GrantGate(w, session, action, version) ==
    IF Broken = "arbitrary-session"
       THEN /\ phase = "active"
            /\ leaseActive
            /\ owners = {w}
            /\ capValid[w]
            /\ capGeneration[w] = generation
            /\ action \in AllowedActions
            /\ version = heldVersion[w]
            /\ version = capabilityVersion
    ELSE IF Broken = "action-confusion"
       THEN /\ phase = "active"
            /\ leaseActive
            /\ owners = {w}
            /\ capValid[w]
            /\ capSession[w] = session
            /\ session = SlackSession
            /\ capGeneration[w] = generation
            /\ version = heldVersion[w]
            /\ version = capabilityVersion
    ELSE IF Broken = "stale-generation"
       THEN LocalStaleGate(w, session, action, version)
    ELSE IF Broken = "rotated-capability"
       THEN RotatedGate(w, session, action, version)
    ELSE CorrectGate(w, session, action, version)

Read(w, session, action, version) ==
    /\ session \in Sessions
    /\ action \in Actions
    /\ version \in Versions
    /\ GrantGate(w, session, action, version)
    /\ unauthorizedReadEver' = (unauthorizedReadEver \/
         ~CorrectGate(w, session, action, version))
    /\ selectedEvent' =
         [selectedEvent EXCEPT ![w] =
             IF session = SlackSession /\ action = "events:read" /\ cursor < 2
             THEN IF Broken = "skip-cursor" /\ cursor = 0 THEN 2 ELSE cursor + 1
             ELSE NoEvent]
    /\ UNCHANGED <<phase, transport, owners, leaseActive, generation,
                    capabilityVersion, capSession, capGeneration, capValid,
                    heldVersion, staleVersion, postedEvent, cursor,
                    cursorHighWater, postCount, stalePostEver, staleAckEver,
                    ackWithoutPostEver, nonContiguousAckEver, terminalEarlyEver>>

Renew(w, version) ==
    /\ CorrectGate(w, SlackSession, "lease:renew", version)
    /\ capabilityVersion < 3
    /\ capabilityVersion' = capabilityVersion + 1
    /\ staleVersion' = [staleVersion EXCEPT ![w] = heldVersion[w]]
    /\ heldVersion' = [heldVersion EXCEPT ![w] = capabilityVersion']
    /\ UNCHANGED <<phase, transport, owners, leaseActive, generation,
                    capSession, capGeneration, capValid, selectedEvent,
                    postedEvent, cursor, cursorHighWater, postCount,
                    unauthorizedReadEver, stalePostEver, staleAckEver,
                    ackWithoutPostEver, nonContiguousAckEver, terminalEarlyEver>>

Post(w, version) ==
    /\ selectedEvent[w] \in Events
    /\ postCount[selectedEvent[w]] < 2
    /\ IF Broken = "stale-post"
          THEN LocalStaleGate(w, SlackSession, "events:read", version)
          ELSE CorrectGate(w, SlackSession, "events:read", version)
    /\ stalePostEver' = (stalePostEver \/
         ~CorrectGate(w, SlackSession, "events:read", version))
    /\ postedEvent' = [postedEvent EXCEPT ![w] = selectedEvent[w]]
    /\ postCount' = [postCount EXCEPT ![selectedEvent[w]] = @ + 1]
    /\ UNCHANGED <<phase, transport, owners, leaseActive, generation,
                    capabilityVersion, capSession, capGeneration, capValid,
                    heldVersion, staleVersion, selectedEvent, cursor,
                    cursorHighWater, unauthorizedReadEver, staleAckEver,
                    ackWithoutPostEver, nonContiguousAckEver, terminalEarlyEver>>

AckAllowed(w, event, version) ==
    \/ /\ CorrectGate(w, SlackSession, "cursor:ack", version)
       /\ postedEvent[w] = event
       /\ event = cursor + 1
    \/ /\ Broken = "ack-before-post"
       /\ CorrectGate(w, SlackSession, "cursor:ack", version)
       /\ event = cursor + 1
    \/ /\ Broken = "skip-cursor"
       /\ CorrectGate(w, SlackSession, "cursor:ack", version)
       /\ postedEvent[w] = event
       /\ event > cursor
    \/ /\ Broken = "rewind-cursor"
       /\ CorrectGate(w, SlackSession, "cursor:ack", version)
       /\ postCount[event] > 0
       /\ event < cursor
    \/ /\ Broken = "stale-ack"
       /\ LocalStaleGate(w, SlackSession, "cursor:ack", version)
       /\ postedEvent[w] = event
       /\ event = cursor + 1

Ack(w, event, version) ==
    /\ event \in Events
    /\ version \in Versions
    /\ AckAllowed(w, event, version)
    /\ staleAckEver' = (staleAckEver \/
         ~CorrectGate(w, SlackSession, "cursor:ack", version))
    /\ ackWithoutPostEver' = (ackWithoutPostEver \/ postCount[event] = 0)
    /\ nonContiguousAckEver' = (nonContiguousAckEver \/ event # cursor + 1)
    /\ cursor' = event
    /\ cursorHighWater' = IF event > cursorHighWater THEN event ELSE cursorHighWater
    /\ UNCHANGED <<phase, transport, owners, leaseActive, generation,
                    capabilityVersion, capSession, capGeneration, capValid,
                    heldVersion, staleVersion, selectedEvent, postedEvent,
                    postCount, unauthorizedReadEver, stalePostEver,
                    terminalEarlyEver>>

Expire ==
    /\ phase = "active"
    /\ leaseActive
    /\ owners # {}
    /\ leaseActive' = FALSE
    /\ owners' = {}
    /\ UNCHANGED <<phase, transport, generation, capabilityVersion,
                    capSession, capGeneration, capValid, heldVersion,
                    staleVersion, selectedEvent, postedEvent, cursor,
                    cursorHighWater, postCount, unauthorizedReadEver,
                    stalePostEver, staleAckEver, ackWithoutPostEver,
                    nonContiguousAckEver, terminalEarlyEver>>

Terminalize ==
    /\ phase = "active"
    /\ (cursor = 2 \/ Broken = "terminal-early")
    /\ phase' = "terminal"
    /\ owners' = {}
    /\ leaseActive' = FALSE
    /\ terminalEarlyEver' = (terminalEarlyEver \/ cursor # 2)
    /\ UNCHANGED <<transport, generation, capabilityVersion, capSession,
                    capGeneration, capValid, heldVersion, staleVersion,
                    selectedEvent, postedEvent, cursor, cursorHighWater,
                    postCount, unauthorizedReadEver, stalePostEver,
                    staleAckEver, ackWithoutPostEver, nonContiguousAckEver>>

Next ==
    \/ Activate
    \/ \E w \in Workers: Claim(w)
    \/ \E w \in Workers, session \in Sessions, action \in Actions,
          version \in Versions: Read(w, session, action, version)
    \/ \E w \in Workers, version \in Versions: Renew(w, version)
    \/ \E w \in Workers, version \in Versions: Post(w, version)
    \/ \E w \in Workers, event \in Events, version \in Versions:
          Ack(w, event, version)
    \/ Expire
    \/ Terminalize

Spec == Init /\ [][Next]_vars

ExclusiveOwner == Cardinality(owners) <= 1
OwnerRequiresActiveBinding == owners # {} => phase = "active" /\ leaseActive
ExclusiveTransport == transport # "both"
AuthorizedReadsOnly == ~unauthorizedReadEver
PostsRequireCurrentLease == ~stalePostEver
AcksRequireCurrentCapability == ~staleAckEver
AcksRequireSuccessfulPost == ~ackWithoutPostEver
CursorIsContiguous == ~nonContiguousAckEver
CursorNeverRegresses == cursor = cursorHighWater
AcknowledgedPrefixWasPosted ==
    \A event \in Events: event <= cursor => postCount[event] > 0
TerminalAfterAllEvents == ~terminalEarlyEver

=============================================================================
