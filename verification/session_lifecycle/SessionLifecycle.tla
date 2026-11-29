-------------------------- MODULE SessionLifecycle --------------------------
EXTENDS Naturals

CONSTANTS MaxVersion, FenceDeletion, FenceReplay, RejectUnknown
Canonical == {"creating", "starting", "active", "running", "suspending",
              "suspended", "resuming", "terminating", "terminated", "stopped",
              "unhealthy", "error", "timeout", "unknown"}
Inputs == Canonical \cup {"stable", "surprise"}
Normalize(s) == IF s = "stable" THEN "active" ELSE s

VARIABLES status, version, deletionFloor, maxAccepted
vars == <<status, version, deletionFloor, maxAccepted>>

Init == /\ status = "creating"
        /\ version = 0
        /\ deletionFloor = 0
        /\ maxAccepted = 0

Phase(s) == CASE s = "terminating" -> 1
              [] s = "terminated" -> 2
              [] OTHER -> 0

CanSet(s) == /\ (s \in Canonical \/ ~RejectUnknown)
             /\ (~FenceDeletion \/ Phase(s) >= Phase(status))

Observe(s, t) == /\ status' = s
                 /\ version' = t
                 /\ deletionFloor' = IF Phase(s) > deletionFloor
                                        THEN Phase(s) ELSE deletionFloor
                 /\ maxAccepted' = IF t > maxAccepted THEN t ELSE maxAccepted

\* Each successful update is one holding of KubernetesSession.mutex.
\* Local timestamps are strictly after the last accepted version.
SetStatus(s, t) == /\ CanSet(s)
                /\ s # status
                /\ t > version
                /\ Observe(s, t)

SetStatusSilentAt(s, t) == /\ CanSet(s)
                           /\ (t > version \/ (~FenceReplay /\ status = "creating"))
                           /\ Observe(s, t)

Next == \E input \in Inputs, t \in 1..MaxVersion :
          SetStatus(Normalize(input), t) \/ SetStatusSilentAt(Normalize(input), t)

Spec == Init /\ [][Next]_vars
DeletionNeverRegresses == Phase(status) = deletionFloor
StatusVersionNeverRegresses == version = maxAccepted
OnlyCanonicalStatus == status \in Canonical
=============================================================================
