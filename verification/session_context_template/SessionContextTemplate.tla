---------------------- MODULE SessionContextTemplate ----------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES template, snapshot, source, route, start, recoverable

vars == <<template, snapshot, source, route, start, recoverable>>

Init ==
    /\ template = "absent" /\ snapshot = FALSE /\ source = "live"
    /\ route = "live" /\ start = "none" /\ recoverable = FALSE

Reserve ==
    /\ template = "absent" /\ source = "live"
    /\ template' = "preparing"
    /\ UNCHANGED <<snapshot, source, route, start, recoverable>>

Snapshot ==
    /\ template = "preparing" /\ ~snapshot
    /\ snapshot' = TRUE
    /\ UNCHANGED <<template, source, route, start, recoverable>>

Retire ==
    /\ template = "preparing" /\ snapshot /\ source = "live"
    /\ source' = "retired" /\ recoverable' = TRUE
    /\ UNCHANGED <<template, snapshot, route, start>>

PublishRoute ==
    /\ template = "preparing" /\ source = "retired"
    /\ route' = "templated"
    /\ UNCHANGED <<template, snapshot, source, start, recoverable>>

PublishReady ==
    /\ template = "preparing"
    /\ (snapshot \/ Broken = "early-ready")
    /\ (route = "templated" \/ Broken \in {"route-order", "early-ready"})
    /\ template' = "ready" /\ recoverable' = FALSE
    /\ UNCHANGED <<snapshot, source, route, start>>

StartSession ==
    /\ start = "none"
    /\ (template = "ready" \/ Broken = "accept-preparing")
    /\ start' = "accepted"
    /\ UNCHANGED <<template, snapshot, source, route, recoverable>>

LoseRecovery ==
    /\ Broken = "drop-recovery" /\ recoverable
    /\ recoverable' = FALSE
    /\ UNCHANGED <<template, snapshot, source, route, start>>

Next == Reserve \/ Snapshot \/ Retire \/ PublishRoute \/ PublishReady \/ StartSession \/ LoseRecovery
Spec == Init /\ [][Next]_vars

SnapshotBeforeReady == template = "ready" => snapshot
RouteBeforeReady == template = "ready" => route = "templated"
ReadyOnlyStart == start = "accepted" => template = "ready"
FailedFinalizationRecoverable == template = "preparing" /\ source = "retired" => recoverable
=============================================================================
