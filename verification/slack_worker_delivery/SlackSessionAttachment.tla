--------------------- MODULE SlackSessionAttachment ---------------------
EXTENDS Naturals, FiniteSets, TLC

CONSTANT Broken

Workers == {"worker-a", "worker-b"}
Actors == {"allowed-user", "denied-user"}
AllowedActor == "allowed-user"
Sessions == {"new-session", "existing-session", "foreign-session", "stopped-session"}
AuthorizedSessions == {"new-session", "existing-session", "stopped-session"}
InitiallyLiveSessions == {"new-session", "existing-session", "foreign-session"}
Threads == {"thread-a", "thread-b"}
Events == {"event-1", "event-2"}
Generations == 0..2
NoSession == "none"
NoThread == "none"
NoEvent == "none"

VARIABLES attachment, boundSession, boundThread, attachmentGeneration,
          liveSessions, issuedEvents,
          capValid, capSession, capThread, capGeneration, capEvent, capUsed,
          eventSendCount,
          unauthorizedAttachEver, inactiveAttachEver, overwriteEver,
          unauthorizedIssueEver, invalidSendEver, replaySendEver

vars == <<attachment, boundSession, boundThread, attachmentGeneration,
          liveSessions, issuedEvents,
          capValid, capSession, capThread, capGeneration, capEvent, capUsed,
          eventSendCount,
          unauthorizedAttachEver, inactiveAttachEver, overwriteEver,
          unauthorizedIssueEver, invalidSendEver, replaySendEver>>

TypeOK ==
    /\ attachment \in {"absent", "attached"}
    /\ boundSession \in Sessions \cup {NoSession}
    /\ boundThread \in Threads \cup {NoThread}
    /\ attachmentGeneration \in Generations
    /\ liveSessions \subseteq Sessions
    /\ issuedEvents \subseteq Events
    /\ capValid \in [Workers -> BOOLEAN]
    /\ capSession \in [Workers -> Sessions \cup {NoSession}]
    /\ capThread \in [Workers -> Threads \cup {NoThread}]
    /\ capGeneration \in [Workers -> Generations]
    /\ capEvent \in [Workers -> Events \cup {NoEvent}]
    /\ capUsed \in [Workers -> BOOLEAN]
    /\ eventSendCount \in [Events -> 0..2]
    /\ unauthorizedAttachEver \in BOOLEAN
    /\ inactiveAttachEver \in BOOLEAN
    /\ overwriteEver \in BOOLEAN
    /\ unauthorizedIssueEver \in BOOLEAN
    /\ invalidSendEver \in BOOLEAN
    /\ replaySendEver \in BOOLEAN

Init ==
    /\ attachment = "absent"
    /\ boundSession = NoSession
    /\ boundThread = NoThread
    /\ attachmentGeneration = 0
    /\ liveSessions = InitiallyLiveSessions
    /\ issuedEvents = {}
    /\ capValid = [w \in Workers |-> FALSE]
    /\ capSession = [w \in Workers |-> NoSession]
    /\ capThread = [w \in Workers |-> NoThread]
    /\ capGeneration = [w \in Workers |-> 0]
    /\ capEvent = [w \in Workers |-> NoEvent]
    /\ capUsed = [w \in Workers |-> FALSE]
    /\ eventSendCount = [event \in Events |-> 0]
    /\ unauthorizedAttachEver = FALSE
    /\ inactiveAttachEver = FALSE
    /\ overwriteEver = FALSE
    /\ unauthorizedIssueEver = FALSE
    /\ invalidSendEver = FALSE
    /\ replaySendEver = FALSE

CorrectAttachGate(actor, session) ==
    /\ attachment = "absent"
    /\ actor = AllowedActor
    /\ session \in AuthorizedSessions
    /\ session \in liveSessions
    /\ attachmentGeneration < 2

AttachGate(actor, session) ==
    IF Broken = "unauthorized-user-attach"
       THEN /\ attachment = "absent"
            /\ session \in AuthorizedSessions
            /\ session \in liveSessions
            /\ attachmentGeneration < 2
    ELSE IF Broken = "unauthorized-session-attach"
       THEN /\ attachment = "absent"
            /\ actor = AllowedActor
            /\ session \in liveSessions
            /\ attachmentGeneration < 2
    ELSE IF Broken = "inactive-session-attach"
       THEN /\ attachment = "absent"
            /\ actor = AllowedActor
            /\ session \in AuthorizedSessions
            /\ attachmentGeneration < 2
    ELSE IF Broken = "overwrite-attachment"
       THEN /\ actor = AllowedActor
            /\ session \in AuthorizedSessions
            /\ session \in liveSessions
            /\ attachmentGeneration < 2
    ELSE CorrectAttachGate(actor, session)

Attach(actor, session, thread) ==
    /\ actor \in Actors
    /\ session \in Sessions
    /\ thread \in Threads
    /\ AttachGate(actor, session)
    /\ attachment' = "attached"
    /\ boundSession' = session
    /\ boundThread' = thread
    /\ attachmentGeneration' = attachmentGeneration + 1
    /\ unauthorizedAttachEver' = (unauthorizedAttachEver \/
         actor # AllowedActor \/ session \notin AuthorizedSessions)
    /\ inactiveAttachEver' = (inactiveAttachEver \/ session \notin liveSessions)
    /\ overwriteEver' = (overwriteEver \/ attachment # "absent")
    /\ UNCHANGED <<liveSessions, issuedEvents, capValid, capSession,
                    capThread, capGeneration, capEvent, capUsed,
                    eventSendCount, unauthorizedIssueEver,
                    invalidSendEver, replaySendEver>>

Detach ==
    /\ attachment = "attached"
    /\ attachment' = "absent"
    /\ boundSession' = NoSession
    /\ boundThread' = NoThread
    /\ UNCHANGED <<attachmentGeneration, liveSessions, issuedEvents,
                    capValid, capSession, capThread, capGeneration,
                    capEvent, capUsed, eventSendCount,
                    unauthorizedAttachEver, inactiveAttachEver, overwriteEver,
                    unauthorizedIssueEver, invalidSendEver, replaySendEver>>

StopSession(session) ==
    /\ session \in liveSessions
    /\ liveSessions' = liveSessions \ {session}
    /\ UNCHANGED <<attachment, boundSession, boundThread,
                    attachmentGeneration, issuedEvents, capValid,
                    capSession, capThread, capGeneration, capEvent, capUsed,
                    eventSendCount, unauthorizedAttachEver,
                    inactiveAttachEver, overwriteEver, unauthorizedIssueEver,
                    invalidSendEver, replaySendEver>>

AuthorizedIssueGate(actor, thread) ==
    /\ attachment = "attached"
    /\ actor = AllowedActor
    /\ thread = boundThread
    /\ boundSession \in liveSessions

CorrectIssueGate(actor, thread, event) ==
    /\ AuthorizedIssueGate(actor, thread)
    /\ event \notin issuedEvents

IssueGate(actor, thread, event) ==
    IF Broken = "unauthorized-user-send"
       THEN /\ attachment = "attached"
            /\ thread = boundThread
            /\ boundSession \in liveSessions
            /\ event \notin issuedEvents
    ELSE IF Broken = "duplicate-event-issue"
       THEN /\ attachment = "attached"
            /\ actor = AllowedActor
            /\ thread = boundThread
            /\ boundSession \in liveSessions
    ELSE CorrectIssueGate(actor, thread, event)

IssueSendCapability(w, actor, thread, event) ==
    /\ w \in Workers
    /\ actor \in Actors
    /\ thread \in Threads
    /\ event \in Events
    /\ IssueGate(actor, thread, event)
    /\ capValid' = [capValid EXCEPT ![w] = TRUE]
    /\ capSession' = [capSession EXCEPT ![w] = boundSession]
    /\ capThread' = [capThread EXCEPT ![w] = boundThread]
    /\ capGeneration' = [capGeneration EXCEPT ![w] = attachmentGeneration]
    /\ capEvent' = [capEvent EXCEPT ![w] = event]
    /\ capUsed' = [capUsed EXCEPT ![w] = FALSE]
    /\ issuedEvents' = issuedEvents \cup {event}
    /\ unauthorizedIssueEver' = (unauthorizedIssueEver \/
         ~AuthorizedIssueGate(actor, thread))
    /\ UNCHANGED <<attachment, boundSession, boundThread,
                    attachmentGeneration, liveSessions, eventSendCount,
                    unauthorizedAttachEver, inactiveAttachEver, overwriteEver,
                    invalidSendEver, replaySendEver>>

CurrentAttachmentGate(w, session, thread) ==
    /\ attachment = "attached"
    /\ boundSession \in liveSessions
    /\ capValid[w]
    /\ capSession[w] = session
    /\ session = boundSession
    /\ capThread[w] = thread
    /\ thread = boundThread
    /\ capGeneration[w] = attachmentGeneration

CorrectSendGate(w, session, thread) ==
    /\ CurrentAttachmentGate(w, session, thread)
    /\ ~capUsed[w]

SendGate(w, session, thread) ==
    IF Broken = "wrong-session-send"
       THEN /\ attachment = "attached"
            /\ boundSession \in liveSessions
            /\ capValid[w]
            /\ ~capUsed[w]
            /\ capThread[w] = thread
            /\ thread = boundThread
            /\ capGeneration[w] = attachmentGeneration
    ELSE IF Broken = "wrong-thread-send"
       THEN /\ attachment = "attached"
            /\ boundSession \in liveSessions
            /\ capValid[w]
            /\ ~capUsed[w]
            /\ capSession[w] = session
            /\ session = boundSession
            /\ capGeneration[w] = attachmentGeneration
    ELSE IF Broken = "stale-attachment-send"
       THEN /\ attachment = "attached"
            /\ boundSession \in liveSessions
            /\ capValid[w]
            /\ ~capUsed[w]
            /\ capSession[w] = session
            /\ session = boundSession
            /\ capThread[w] = thread
            /\ thread = boundThread
    ELSE IF Broken = "stopped-session-send"
       THEN /\ attachment = "attached"
            /\ capValid[w]
            /\ ~capUsed[w]
            /\ capSession[w] = session
            /\ session = boundSession
            /\ capThread[w] = thread
            /\ thread = boundThread
            /\ capGeneration[w] = attachmentGeneration
    ELSE IF Broken = "replay-send"
       THEN /\ attachment = "attached"
            /\ boundSession \in liveSessions
            /\ capValid[w]
            /\ capSession[w] = session
            /\ session = boundSession
            /\ capThread[w] = thread
            /\ thread = boundThread
            /\ capGeneration[w] = attachmentGeneration
    ELSE CorrectSendGate(w, session, thread)

Send(w, session, thread) ==
    /\ w \in Workers
    /\ session \in Sessions
    /\ thread \in Threads
    /\ capEvent[w] \in Events
    /\ eventSendCount[capEvent[w]] < 2
    /\ SendGate(w, session, thread)
    /\ eventSendCount' = [eventSendCount EXCEPT ![capEvent[w]] = @ + 1]
    /\ invalidSendEver' = (invalidSendEver \/ ~CurrentAttachmentGate(w, session, thread))
    /\ replaySendEver' = (replaySendEver \/ capUsed[w])
    /\ capUsed' = [capUsed EXCEPT ![w] = TRUE]
    /\ capValid' = [capValid EXCEPT ![w] = IF Broken = "replay-send" THEN TRUE ELSE FALSE]
    /\ UNCHANGED <<attachment, boundSession, boundThread,
                    attachmentGeneration, liveSessions, issuedEvents,
                    capSession, capThread, capGeneration, capEvent,
                    unauthorizedAttachEver, inactiveAttachEver, overwriteEver,
                    unauthorizedIssueEver>>

Next ==
    \/ \E actor \in Actors, session \in Sessions, thread \in Threads:
          Attach(actor, session, thread)
    \/ Detach
    \/ \E session \in Sessions: StopSession(session)
    \/ \E w \in Workers, actor \in Actors, thread \in Threads, event \in Events:
          IssueSendCapability(w, actor, thread, event)
    \/ \E w \in Workers, session \in Sessions, thread \in Threads:
          Send(w, session, thread)

Spec == Init /\ [][Next]_vars

AttachmentShape ==
    IF attachment = "absent"
    THEN boundSession = NoSession /\ boundThread = NoThread
    ELSE boundSession \in Sessions /\ boundThread \in Threads
AttachedSessionIsAuthorized == ~unauthorizedAttachEver
AttachedSessionIsLiveAtAttach == ~inactiveAttachEver
AttachmentCannotBeOverwritten == ~overwriteEver
SendCapabilityIssuedByAuthorizedEvent == ~unauthorizedIssueEver
SendTargetsCurrentAttachment == ~invalidSendEver
SendCapabilityIsOneTime == ~replaySendEver
SlackEventHasAtMostOneSend == \A event \in Events: eventSendCount[event] <= 1

=============================================================================
