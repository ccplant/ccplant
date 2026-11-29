------------------------ MODULE WebhookDelivery ------------------------
EXTENDS Naturals

CONSTANT Broken
Deliveries == {"a", "b"}
States == {"unseen", "processing", "processed", "skipped", "failed"}

VARIABLES state, processed, skipped, failed, sessionCount
vars == <<state, processed, skipped, failed, sessionCount>>

Init ==
  /\ state = [d \in Deliveries |-> "unseen"]
  /\ processed = {}
  /\ skipped = {}
  /\ failed = {}
  /\ sessionCount = [d \in Deliveries |-> 0]

Claim(d) ==
  /\ state[d] = "unseen" \/ Broken = "claim-guard"
  /\ state' = [state EXCEPT ![d] = "processing"]
  /\ UNCHANGED <<processed, skipped, failed, sessionCount>>

Process(d) ==
  /\ state[d] = "processing" \/ (Broken = "terminal-guard" /\ state[d] \in {"skipped", "failed"})
  /\ state' = [state EXCEPT ![d] = "processed"]
  /\ processed' = processed \cup {d}
  /\ sessionCount' = [sessionCount EXCEPT ![d] = @ + 1]
  /\ UNCHANGED <<skipped, failed>>

Skip(d) ==
  /\ state[d] = "processing" \/ (Broken = "terminal-guard" /\ state[d] \in {"processed", "failed"})
  /\ state' = [state EXCEPT ![d] = "skipped"]
  /\ skipped' = skipped \cup {d}
  /\ UNCHANGED <<processed, failed, sessionCount>>

Fail(d) ==
  /\ state[d] = "processing" \/ (Broken = "terminal-guard" /\ state[d] \in {"processed", "skipped"})
  /\ state' = [state EXCEPT ![d] = "failed"]
  /\ failed' = failed \cup {d}
  /\ UNCHANGED <<processed, skipped, sessionCount>>

Retry(d) ==
  /\ state[d] # "unseen"
  /\ IF Broken = "retry-side-effect"
        THEN /\ state' = state
             /\ sessionCount' = [sessionCount EXCEPT ![d] = @ + 1]
             /\ UNCHANGED <<processed, skipped, failed>>
        ELSE UNCHANGED vars

Next == \E d \in Deliveries: Claim(d) \/ Process(d) \/ Skip(d) \/ Fail(d) \/ Retry(d)
Spec == Init /\ [][Next]_vars

KnownState == \A d \in Deliveries: state[d] \in States
TerminalExclusive ==
  /\ processed \cap skipped = {}
  /\ processed \cap failed = {}
  /\ skipped \cap failed = {}
AtMostOneSession == \A d \in Deliveries: sessionCount[d] <= 1
SessionOnlyWhenProcessed == \A d \in Deliveries: sessionCount[d] > 0 => d \in processed
=======================================================================
