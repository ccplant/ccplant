---------------------- MODULE SessionContextTemplate ----------------------
EXTENDS Naturals

CONSTANT Broken
VARIABLES template, snapshot, source, route, start

vars == <<template, snapshot, source, route, start>>

Init ==
    /\ template = "absent" /\ snapshot = FALSE /\ source = "live"
    /\ route = "live" /\ start = "none"

Reserve ==
    /\ template = "absent" /\ source = "live"
    /\ template' = "preparing"
    /\ UNCHANGED <<snapshot, source, route, start>>

Snapshot ==
    /\ template = "preparing" /\ ~snapshot
    /\ snapshot' = TRUE
    /\ UNCHANGED <<template, source, route, start>>

PublishReady ==
    /\ template = "preparing"
    /\ (snapshot \/ Broken = "early-ready")
    /\ template' = "ready"
    /\ source' = IF Broken = "retire" THEN "retired" ELSE source
    /\ route' = IF Broken = "hide" THEN "templated" ELSE route
    /\ UNCHANGED <<snapshot, start>>

StartSession ==
    /\ start = "none"
    /\ (template = "ready" \/ Broken = "accept-preparing")
    /\ start' = "accepted"
    /\ UNCHANGED <<template, snapshot, source, route>>

Next == Reserve \/ Snapshot \/ PublishReady \/ StartSession
Spec == Init /\ [][Next]_vars

SnapshotBeforeReady == template = "ready" => snapshot
SourcePreserved == source = "live"
RoutePreserved == route = "live"
ReadyOnlyStart == start = "accepted" => template = "ready"
=============================================================================
