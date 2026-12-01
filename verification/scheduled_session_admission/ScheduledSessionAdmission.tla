------------------- MODULE ScheduledSessionAdmission -------------------
EXTENDS Naturals, Sequences

CONSTANTS OneShot, Broken
VARIABLES schedule, due, pending, execution, lease, expired, awaiting,
          admitted, dispatches, history, session, deletionFloor, blocked, stale

vars == <<schedule, due, pending, execution, lease, expired, awaiting,
          admitted, dispatches, history, session, deletionFloor, blocked, stale>>

Init ==
    /\ schedule = "active" /\ due = FALSE
    /\ pending = 0 /\ execution = 0 /\ lease = 0 /\ expired = FALSE
    /\ awaiting = FALSE /\ admitted = FALSE
    /\ dispatches = <<>> /\ history = <<>> /\ session = "absent"
    /\ deletionFloor = 0 /\ blocked = FALSE /\ stale = FALSE

MakeDue ==
    /\ ~due /\ pending = 0 /\ schedule # "deleted" /\ schedule # "completed"
    /\ due' = TRUE
    /\ UNCHANGED <<schedule, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, session, deletionFloor, blocked, stale>>

Pause ==
    /\ schedule = "active" /\ schedule' = "paused"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, deletionFloor, blocked, stale>>

Resume ==
    /\ schedule = "paused" /\ schedule' = "active"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, deletionFloor, blocked, stale>>

Delete ==
    /\ schedule # "deleted" /\ schedule' = "deleted"
    /\ UNCHANGED <<due, pending, execution, lease, expired, awaiting, admitted,
                   dispatches, history, session, deletionFloor, blocked, stale>>

Claim ==
    /\ pending = 0 /\ execution < 2 /\ due
    /\ schedule = "active" \/ Broken = "inactive"
    /\ execution' = execution + 1 /\ pending' = execution'
    /\ lease' = 1 /\ expired' = FALSE /\ awaiting' = TRUE /\ admitted' = FALSE
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, dispatches, history, session, deletionFloor, stale>>

Manual ==
    /\ pending = 0 /\ execution < 2
    /\ schedule = "active" \/ Broken = "inactive"
    /\ execution' = execution + 1 /\ pending' = execution'
    /\ lease' = 1 /\ expired' = FALSE /\ awaiting' = FALSE /\ admitted' = TRUE
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, dispatches, history, session, deletionFloor, stale>>

Expire ==
    /\ pending # 0 /\ ~expired /\ expired' = TRUE
    /\ UNCHANGED <<schedule, due, pending, execution, lease, awaiting, admitted,
                   dispatches, history, session, deletionFloor, blocked, stale>>

Reclaim ==
    /\ schedule = "active" /\ pending # 0 /\ expired /\ lease = 1
    /\ lease' = 2 /\ expired' = FALSE
    /\ awaiting' = IF Broken = "reset-admission" THEN TRUE ELSE awaiting
    /\ admitted' = IF Broken = "reset-admission" THEN FALSE ELSE admitted
    /\ UNCHANGED <<schedule, due, pending, execution, dispatches, history,
                   session, deletionFloor, blocked, stale>>

Begin(holder) ==
    /\ pending # 0 /\ ~expired /\ awaiting
    /\ schedule = "active" \/ Broken = "delete-admit"
    /\ holder = lease
    /\ awaiting' = FALSE /\ admitted' = TRUE
    /\ blocked' = (blocked \/ schedule # "active")
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired,
                   dispatches, history, session, deletionFloor, stale>>

CreateSession ==
    /\ pending # 0
    /\ admitted \/ Broken = "create-before-admit"
    /\ session = "absent" \/ Broken = "replay"
    /\ session' = "creating" /\ dispatches' = Append(dispatches, pending)
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, history, deletionFloor, blocked, stale>>

StartSession(ok) ==
    /\ session = "creating"
    /\ session' = IF ok THEN "running" ELSE "error"
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, deletionFloor, blocked, stale>>

TerminateSession ==
    /\ session \in {"creating", "running", "error"}
    /\ session' = "terminated" /\ deletionFloor' = 1
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, blocked, stale>>

StaleSession ==
    /\ Broken = "revive-session" /\ session = "terminated"
    /\ session' = "running" /\ stale' = TRUE
    /\ UNCHANGED <<schedule, due, pending, execution, lease, expired, awaiting,
                   admitted, dispatches, history, deletionFloor, blocked>>

Finalize(holder) ==
    /\ pending # 0
    /\ holder = lease \/ Broken = "unfenced-finalize"
    /\ ~awaiting
    /\ history' = Append(history, pending)
    /\ schedule' = IF OneShot /\ Broken # "retry-one-shot" THEN "completed" ELSE schedule
    /\ due' = FALSE /\ pending' = 0 /\ lease' = 0 /\ expired' = FALSE
    /\ awaiting' = FALSE /\ admitted' = FALSE
    /\ stale' = (stale \/ holder # lease)
    /\ UNCHANGED <<execution, dispatches, session, deletionFloor, blocked>>

Next ==
    \/ MakeDue \/ Pause \/ Resume \/ Delete \/ Claim \/ Manual \/ Expire \/ Reclaim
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
OneShotOnce == OneShot => execution <= 1
Fenced == ~stale
TerminalSession == deletionFloor = 0 \/ session = "terminated"
=============================================================================
