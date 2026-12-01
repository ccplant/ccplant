-------------------- MODULE HerdrNotificationBridge --------------------
EXTENDS Naturals

CONSTANT Broken

MaxTurn == 2
Turns == 0..MaxTurn
Settled == {"done", "idle"}
Phases == {"startup", "working", "done", "idle", "blocked", "error"}

VARIABLES phase, turn, started, settled, explicitlyReported, unseen, notificationCount
vars == <<phase, turn, started, settled, explicitlyReported, unseen, notificationCount>>

Init ==
  /\ phase = "startup"
  /\ turn = 0
  /\ started = {}
  /\ settled = {}
  /\ explicitlyReported = {}
  /\ unseen = FALSE
  /\ notificationCount = [t \in Turns |-> 0]

Start ==
  /\ phase \in {"startup", "done", "idle", "blocked", "error"}
  /\ turn < MaxTurn
  /\ turn' = turn + 1
  /\ IF Broken = "skip-working"
        THEN /\ phase' = "done"
             /\ settled' = settled \cup {turn + 1}
             /\ started' = started
             /\ unseen' = TRUE
        ELSE /\ phase' = "working"
             /\ started' = started \cup {turn + 1}
             /\ settled' = settled
             /\ unseen' = FALSE
  /\ UNCHANGED <<explicitlyReported, notificationCount>>

ExplicitReport ==
  /\ phase = "working"
  /\ explicitlyReported' = explicitlyReported \cup {turn}
  /\ UNCHANGED <<phase, turn, started, settled, unseen, notificationCount>>

Complete(nextPhase) ==
  /\ phase = "working"
  /\ nextPhase \in Settled
  /\ phase' = nextPhase
  /\ settled' = settled \cup {turn}
  /\ unseen' = (turn \notin explicitlyReported)
  /\ UNCHANGED <<turn, started, explicitlyReported, notificationCount>>

Stop(nextPhase) ==
  /\ phase = "working"
  /\ nextPhase \in {"blocked", "error"}
  /\ phase' = nextPhase
  /\ unseen' = TRUE
  /\ UNCHANGED <<turn, started, settled, explicitlyReported, notificationCount>>

Idle == UNCHANGED vars

Notify ==
  /\ unseen \/ Broken \in {"startup", "ignore-report"}
  /\ IF Broken = "startup"
        THEN phase \in Settled \cup {"startup"}
        ELSE IF Broken = "blocked"
          THEN phase \in Settled \cup {"blocked", "error"}
          ELSE phase \in Settled
  /\ turn > 0 \/ Broken = "startup"
  /\ turn \notin explicitlyReported \/ Broken = "ignore-report"
  /\ notificationCount[turn] = 0 \/ Broken = "duplicate"
  /\ notificationCount' = [notificationCount EXCEPT ![turn] = @ + 1]
  /\ unseen' = IF Broken = "duplicate" THEN TRUE ELSE FALSE
  /\ UNCHANGED <<phase, turn, started, settled, explicitlyReported>>

Next ==
  \/ Start
  \/ ExplicitReport
  \/ \E nextPhase \in Settled: Complete(nextPhase)
  \/ \E nextPhase \in {"blocked", "error"}: Stop(nextPhase)
  \/ Notify
  \/ Idle

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ phase \in Phases
  /\ turn \in Turns
  /\ started \subseteq Turns
  /\ settled \subseteq Turns
  /\ explicitlyReported \subseteq Turns
  /\ unseen \in BOOLEAN
  /\ notificationCount \in [Turns -> Nat]

NoStartupNotification == notificationCount[0] = 0
NotifyOnlySettled == \A t \in Turns: notificationCount[t] > 0 => t \in settled
NotifyAfterWorking == \A t \in Turns: notificationCount[t] > 0 => t \in started
ExplicitReportSuppressesFallback ==
  \A t \in Turns: t \in explicitlyReported => notificationCount[t] = 0
AtMostOncePerTurn == \A t \in Turns: notificationCount[t] <= 1
=============================================================================
