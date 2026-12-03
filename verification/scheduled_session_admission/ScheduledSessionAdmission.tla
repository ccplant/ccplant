------------------- MODULE ScheduledSessionAdmission -------------------
EXTENDS Naturals, Sequences

CONSTANTS OneShot, Broken
VARIABLES schedule, due, pending, execution, lease, expired, awaiting,
          admitted, dispatches, history, session, runtimeReady, outcome,
          deletionFloor, blocked, stale, unsafeRetry

vars == <<schedule, due, pending, execution, lease, expired, awaiting,
          admitted, dispatches, history, session, runtimeReady, outcome,
          deletionFloor, blocked, stale, unsafeRetry>>

Init ==
    /\ schedule = "active" /\ due = FALSE
    /\ pending = 0 /\ execution = 0 /\ lease = 0 /\ expired = FALSE
    /\ awaiting = FALSE /\ admitted = FALSE
    /\ dispatches = <<>> /\ history = <<>> /\ session = "absent"
    /\ runtimeReady = FALSE /\ outcome = "none"
    /\ deletionFloor = 0 /\ blocked = FALSE /\ stale = FALSE /\ unsafeRetry = FALSE

MakeDue ==
    /\ ~due /\ pending = 0 /\ schedule # "deleted" /\ schedule # "completed"
    /\ due' = TRUE
    /\ UNCHANGED <<schedule, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, blocked, stale, unsafeRetry>>

Pause ==
    /\ schedule = "active" /\ schedule' = "paused"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, blocked, stale, unsafeRetry>>

Resume ==
    /\ schedule = "paused" /\ schedule' = "active"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, blocked, stale, unsafeRetry>>

Delete ==
    /\ schedule # "deleted" /\ schedule' = "deleted"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, blocked, stale, unsafeRetry>>

Claim ==
    /\ pending = 0 /\ execution < 2 /\ due
    /\ schedule = "active" \/ Broken = "inactive"
    /\ execution' = execution + 1 /\ pending' = execution'
    /\ lease' = 1 /\ expired' = FALSE /\ awaiting' = TRUE /\ admitted' = FALSE
    /\ runtimeReady' = FALSE /\ outcome' = "none"
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, dispatches, history, session, deletionFloor, stale, unsafeRetry>>

Manual ==
    /\ pending = 0 /\ execution < 2
    /\ schedule = "active" \/ Broken = "inactive"
    /\ execution' = execution + 1 /\ pending' = execution'
    /\ lease' = 1 /\ expired' = FALSE /\ awaiting' = FALSE /\ admitted' = TRUE
    /\ runtimeReady' = FALSE /\ outcome' = "none"
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, dispatches, history, session, deletionFloor, stale, unsafeRetry>>

RetryManual ==
    /\ schedule = "completed" /\ pending = 0 /\ execution < 2
    /\ outcome = "failed-known" \/ Broken = "retry-one-shot"
    /\ execution' = execution + 1 /\ pending' = execution'
    /\ lease' = 1 /\ expired' = FALSE /\ awaiting' = FALSE /\ admitted' = TRUE
    /\ runtimeReady' = FALSE /\ outcome' = "none" /\ schedule' = "active"
    /\ unsafeRetry' = (unsafeRetry \/ outcome # "failed-known")
    /\ UNCHANGED <<due, dispatches, history, session, deletionFloor, blocked, stale>>

Expire ==
    /\ pending # 0 /\ ~expired /\ expired' = TRUE
    /\ UNCHANGED <<schedule, due, pending, execution, lease, awaiting, admitted,
                   dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, blocked, stale, unsafeRetry>>

Reclaim ==
    /\ schedule = "active" /\ pending # 0 /\ expired /\ lease = 1
    /\ lease' = 2 /\ expired' = FALSE
    /\ awaiting' = IF Broken = "reset-admission" THEN TRUE ELSE awaiting
    /\ admitted' = IF Broken = "reset-admission" THEN FALSE ELSE admitted
    /\ UNCHANGED <<schedule, due, pending, execution, dispatches, history,
                   session, runtimeReady, outcome, deletionFloor, blocked, stale, unsafeRetry>>

Begin(holder) ==
    /\ pending # 0 /\ ~expired /\ awaiting
    /\ schedule = "active" \/ Broken = "delete-admit"
    /\ holder = lease
    /\ awaiting' = FALSE /\ admitted' = TRUE
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired,
                   dispatches, history, session, runtimeReady, outcome,
                   deletionFloor, stale, unsafeRetry>>

CreateSession ==
    /\ pending # 0
    /\ admitted \/ Broken = "create-before-admit"
    /\ (session \in {"absent", "terminated"} \/ Broken = "replay")
    /\ (~(\E i \in DOMAIN dispatches: dispatches[i] = pending) \/ Broken = "replay")
    /\ session' = "creating" /\ dispatches' = Append(dispatches, pending)
    /\ runtimeReady' = FALSE /\ deletionFloor' = 0
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, history, outcome, blocked, stale, unsafeRetry>>

StartSession(ok) ==
    /\ session = "creating"
    /\ pending # 0
    /\ \E i \in DOMAIN dispatches: dispatches[i] = pending
    /\ session' = IF ok THEN "running" ELSE "error"
    /\ runtimeReady' = ok
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, outcome, deletionFloor,
                   blocked, stale, unsafeRetry>>

TerminateSession ==
    /\ session \in {"creating", "running", "error"}
    /\ session' = "terminated" /\ deletionFloor' = 1
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, runtimeReady, outcome,
                   blocked, stale, unsafeRetry>>

StaleSession ==
    /\ Broken = "revive-session" /\ session = "terminated"
    /\ session' = "running" /\ stale' = TRUE
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, runtimeReady, outcome,
                   deletionFloor, blocked, unsafeRetry>>

Finalize(holder) ==
    /\ pending # 0
    /\ holder = lease \/ Broken = "unfenced-finalize"
    /\ ~awaiting
    /\ history' = Append(history, pending)
    /\ outcome' = IF runtimeReady \/ (Broken = "early-success" /\ session = "creating")
                   THEN "success"
                   ELSE IF session = "error" THEN "failed-known" ELSE "failed-unknown"
    /\ schedule' = IF OneShot THEN "completed" ELSE schedule
    /\ due' = FALSE /\ pending' = 0 /\ lease' = 0 /\ expired' = FALSE
    /\ awaiting' = FALSE /\ admitted' = FALSE
    /\ stale' = (stale \/ holder # lease)
    /\ UNCHANGED <<execution, dispatches, session, runtimeReady,
                   deletionFloor, blocked, unsafeRetry>>

Next ==
    \/ MakeDue \/ Pause \/ Resume \/ Delete \/ Claim \/ Manual \/ RetryManual \/ Expire \/ Reclaim
    \/ \E holder \in 1..2: Begin(holder)
    \/ CreateSession
    \/ \E ok \in BOOLEAN: StartSession(ok)
    \/ TerminateSession \/ StaleSession
    \/ \E holder \in 1..2: Finalize(holder)

Spec == Init /\ [][Next]_vars

AdmissionRequired == session = "absent" \/ session = "terminated" \/ admitted \/ Len(history) > 0
ActiveOnly == ~blocked
UniqueDispatch == \A i, j \in DOMAIN dispatches: i # j => dispatches[i] # dispatches[j]
UniqueHistory == \A i, j \in DOMAIN history: i # j => history[i] # history[j]
OneShotRetrySafe == ~unsafeRetry
Fenced == ~stale
TerminalSession == deletionFloor = 0 \/ session = "terminated"
SuccessRequiresRuntimeReady == outcome # "success" \/ runtimeReady
=============================================================================
