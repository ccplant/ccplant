------------------- MODULE SessionProfileVersioning -------------------
EXTENDS Naturals, Sequences, TLC

CONSTANTS MaxRetained, ImplementationRetained, MaxVersion, RestoreTarget, Contents

VARIABLES currentVersion, currentContent, history, expectedContent

vars == <<currentVersion, currentContent, history, expectedContent>>

Init ==
  /\ currentVersion = 1
  /\ currentContent \in Contents
  /\ history = <<>>
  /\ expectedContent = currentContent

Snapshot == [version |-> currentVersion, content |-> currentContent]

Trim(entries) ==
  IF Len(entries) <= ImplementationRetained
  THEN entries
  ELSE SubSeq(entries, 1, ImplementationRetained)

Update ==
  \E content \in Contents:
    /\ currentVersion < MaxVersion
    /\ currentVersion' = currentVersion + 1
    /\ currentContent' = content
    /\ expectedContent' = content
    /\ history' = Trim(<<Snapshot>> \o history)

Rollback ==
  \E index \in 1..Len(history):
    /\ currentVersion < MaxVersion
    /\ currentVersion' = currentVersion + 1
    /\ currentContent' = IF RestoreTarget THEN history[index].content ELSE currentContent
    /\ expectedContent' = history[index].content
    /\ history' = Trim(<<Snapshot>> \o history)

Done == currentVersion = MaxVersion /\ UNCHANGED vars

Next == Update \/ Rollback \/ Done

Spec == Init /\ [][Next]_vars

HistoryWithinLimit == Len(history) <= MaxRetained

HistoryIsContiguous ==
  \A index \in 1..Len(history):
    history[index].version = currentVersion - index

RollbackRestoresSelectedContent == currentContent = expectedContent

=============================================================================
