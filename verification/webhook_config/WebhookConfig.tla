-------------------------- MODULE WebhookConfig --------------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES status, delivery, pauseWaiting, sessions, sessionsAtPause,
          admittedWhilePausing

vars == <<status, delivery, pauseWaiting, sessions, sessionsAtPause,
          admittedWhilePausing>>

Init ==
    /\ status = "active"
    /\ delivery = "idle"
    /\ pauseWaiting = FALSE
    /\ sessions = 0
    /\ sessionsAtPause = 0
    /\ admittedWhilePausing = FALSE

BeginDelivery ==
    /\ delivery = "idle"
    /\ sessions < 2
    /\ status = "active" \/ Broken = "status-guard"
    /\ ~pauseWaiting \/ Broken = "writer-fence"
    /\ delivery' = "admitted"
    /\ admittedWhilePausing' = (admittedWhilePausing \/ pauseWaiting)
    /\ UNCHANGED <<status, pauseWaiting, sessions, sessionsAtPause>>

FinishDelivery ==
    /\ delivery = "admitted"
    /\ delivery' = "idle"
    /\ sessions' = sessions + 1
    /\ UNCHANGED <<status, pauseWaiting, sessionsAtPause,
                   admittedWhilePausing>>

IgnorePausedDelivery ==
    /\ delivery = "idle" /\ status = "paused"
    /\ UNCHANGED vars

RequestPause ==
    /\ status = "active" /\ ~pauseWaiting
    /\ pauseWaiting' = TRUE
    /\ UNCHANGED <<status, delivery, sessions, sessionsAtPause,
                   admittedWhilePausing>>

CommitPause ==
    /\ pauseWaiting
    /\ delivery = "idle" \/ Broken = "no-drain"
    /\ status' = "paused"
    /\ pauseWaiting' = FALSE
    /\ sessionsAtPause' = sessions
    /\ UNCHANGED <<delivery, sessions, admittedWhilePausing>>

Resume ==
    /\ status = "paused"
    /\ status' = "active"
    /\ UNCHANGED <<delivery, pauseWaiting, sessions, sessionsAtPause,
                   admittedWhilePausing>>

Next == BeginDelivery \/ FinishDelivery \/ IgnorePausedDelivery
        \/ RequestPause \/ CommitPause \/ Resume

Spec == Init /\ [][Next]_vars

KnownStatus == status \in {"active", "paused"}
PausedCannotCreate == status = "paused" => sessions = sessionsAtPause
WriterPreventsNewAdmission == ~admittedWhilePausing
=============================================================================
