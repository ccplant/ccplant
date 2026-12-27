------------------------ MODULE ScheduleAccess ------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES phase, version, leaseVersion, stale, started, finalized
vars == <<phase, version, leaseVersion, stale, started, finalized>>
Guards == {"actor","operation","request","owner","scope","reference","lease","target"}
Init == /\ phase = "ready" /\ version = 1 /\ leaseVersion = 0
        /\ stale = {} /\ started = FALSE /\ finalized = FALSE
Claim == /\ phase = "ready" /\ phase' = "claimed" /\ leaseVersion' = version
         /\ UNCHANGED <<version,stale,started,finalized>>
Change == /\ phase \in {"claimed","running"} /\ stale = {} /\ version = 1
          /\ \/ /\ version' = 2 /\ UNCHANGED stale
             \/ /\ \E g \in Guards : stale' = {g}
                /\ UNCHANGED version
          /\ UNCHANGED <<phase,leaseVersion,started,finalized>>
Valid == stale \subseteq {Broken} /\ (leaseVersion = version \/ Broken = "version")
Begin == /\ phase = "claimed" /\ Valid /\ phase' = "running" /\ started' = TRUE
         /\ UNCHANGED <<version,leaseVersion,stale,finalized>>
Finish == /\ phase = "running" /\ Valid /\ phase' = "done" /\ finalized' = TRUE
          /\ UNCHANGED <<version,leaseVersion,stale,started>>
Next == Claim \/ Change \/ Begin \/ Finish
Spec == Init /\ [][Next]_vars
Bound == finalized => (started /\ stale = {} /\ version = leaseVersion)
PermitCurrent == (phase = "claimed" /\ stale = {} /\ version = leaseVersion) => ENABLED Begin
=============================================================================
