------------------- MODULE FrontendSessionProgress -------------------
EXTENDS Naturals

CONSTANT Broken
Owners == {"a", "b"}
CreationStates == {"idle", "creating", "completed", "failed"}
StreamStates == {"disconnected", "connecting", "connected"}
RuntimeStates == {"unknown", "stable", "running", "error"}

VARIABLES owner, generation, creation, stream, runtime, lastEventAt,
          terminalOutcome, wrongOwnerApplied, openedWithoutConnecting, timestampRegressed
vars == <<owner, generation, creation, stream, runtime, lastEventAt,
          terminalOutcome, wrongOwnerApplied, openedWithoutConnecting, timestampRegressed>>

Init ==
  /\ owner = "a"
  /\ generation = 0
  /\ creation = "idle"
  /\ stream = "disconnected"
  /\ runtime = "unknown"
  /\ lastEventAt = 0
  /\ terminalOutcome = "none"
  /\ wrongOwnerApplied = FALSE
  /\ openedWithoutConnecting = FALSE
  /\ timestampRegressed = FALSE

Start(o) ==
  /\ creation = "idle" \/ creation \in {"completed", "failed"}
  /\ owner' = o
  /\ generation' = generation + 1
  /\ creation' = "creating"
  /\ stream' = "connecting"
  /\ runtime' = "unknown"
  /\ lastEventAt' = 0
  /\ terminalOutcome' = "none"
  /\ UNCHANGED <<wrongOwnerApplied, openedWithoutConnecting, timestampRegressed>>

Complete(o, g) ==
  /\ IF Broken = "ownership" THEN TRUE ELSE /\ o = owner /\ g = generation
  /\ IF Broken = "terminal" THEN creation \in CreationStates ELSE creation = "creating"
  /\ creation' = "completed"
  /\ terminalOutcome' = IF terminalOutcome = "none" THEN "completed" ELSE terminalOutcome
  /\ wrongOwnerApplied' = (wrongOwnerApplied \/ o # owner \/ g # generation)
  /\ UNCHANGED <<owner, generation, stream, runtime, lastEventAt, openedWithoutConnecting, timestampRegressed>>

Fail(o, g) ==
  /\ o = owner /\ g = generation
  /\ IF Broken = "terminal" THEN creation \in CreationStates ELSE creation = "creating"
  /\ creation' = "failed"
  /\ runtime' = "error"
  /\ terminalOutcome' = IF terminalOutcome = "none" THEN "failed" ELSE terminalOutcome
  /\ UNCHANGED <<owner, generation, stream, lastEventAt, wrongOwnerApplied, openedWithoutConnecting, timestampRegressed>>

Disconnect(o, g) ==
  /\ o = owner /\ g = generation
  /\ stream' = "disconnected"
  /\ UNCHANGED <<owner, generation, creation, runtime, lastEventAt, terminalOutcome, wrongOwnerApplied, openedWithoutConnecting, timestampRegressed>>

Reconnect(o, g) ==
  /\ o = owner /\ g = generation
  /\ stream = "disconnected"
  /\ stream' = "connecting"
  /\ UNCHANGED <<owner, generation, creation, runtime, lastEventAt, terminalOutcome, wrongOwnerApplied, openedWithoutConnecting, timestampRegressed>>

Open(o, g) ==
  /\ o = owner /\ g = generation
  /\ IF Broken = "reconnect" THEN stream \in StreamStates ELSE stream = "connecting"
  /\ stream' = "connected"
  /\ openedWithoutConnecting' = (openedWithoutConnecting \/ stream # "connecting")
  /\ UNCHANGED <<owner, generation, creation, runtime, lastEventAt, terminalOutcome, wrongOwnerApplied, timestampRegressed>>

Status(o, g, s, t) ==
  /\ o = owner /\ g = generation
  /\ IF Broken = "timestamp" THEN TRUE ELSE t > lastEventAt
  /\ IF runtime = "error" THEN s = "error" ELSE TRUE
  /\ runtime' = s
  /\ lastEventAt' = t
  /\ timestampRegressed' = (timestampRegressed \/ t <= lastEventAt)
  /\ UNCHANGED <<owner, generation, creation, stream, terminalOutcome, wrongOwnerApplied, openedWithoutConnecting>>

Next ==
  \/ \E o \in Owners: Start(o)
  \/ \E o \in Owners, g \in 0..2: Complete(o, g) \/ Fail(o, g) \/ Disconnect(o, g) \/ Reconnect(o, g) \/ Open(o, g)
  \/ \E o \in Owners, g \in 0..2, s \in RuntimeStates, t \in 1..2: Status(o, g, s, t)

Spec == Init /\ [][Next]_vars
TypeOK == creation \in CreationStates /\ stream \in StreamStates /\ runtime \in RuntimeStates
TerminalCreation == terminalOutcome = "none" \/ creation = terminalOutcome
OwnershipFence == ~wrongOwnerApplied
TimestampMonotonic == ~timestampRegressed
ConnectedAfterConnecting == ~openedWithoutConnecting
=====================================================================
