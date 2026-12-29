--------------------------- MODULE NativeSlots ---------------------------
EXTENDS Naturals
CONSTANT Mutation
Leases == 1..3
Slots == 1..2
VARIABLES phase, uid, dirs, recovering, stale
vars == <<phase, uid, dirs, recovering, stale>>

Init ==
    /\ phase = [l \in Leases |-> "new"]
    /\ uid = [l \in Leases |-> 0]
    /\ dirs = {}
    /\ recovering = FALSE
    /\ stale = FALSE

Held(l) == phase[l] \in {"prepared", "running", "draining", "quarantined"}

Reserve(l, s) ==
    /\ ~recovering
    /\ phase[l] = "new"
    /\ s \notin dirs \/ Mutation = "share-uid"
    /\ dirs' = dirs \cup {s}
    /\ uid' = [uid EXCEPT ![l] = s]
    /\ phase' = [phase EXCEPT ![l] = "prepared"]
    /\ UNCHANGED <<recovering, stale>>

Commit(l) ==
    /\ phase[l] = "prepared"
    /\ phase' = [phase EXCEPT ![l] = "running"]
    /\ UNCHANGED <<uid, dirs, recovering, stale>>

Disconnect(l) ==
    /\ phase[l] \in {"prepared", "running"}
    /\ phase' = [phase EXCEPT ![l] = "draining"]
    /\ dirs' = IF Mutation = "early-release" THEN dirs \ {uid[l]} ELSE dirs
    /\ UNCHANGED <<uid, recovering, stale>>

\* Success includes populated=0 and removal. Failure includes unknown state.
Drain(l, ok) ==
    /\ phase[l] = "draining"
    /\ phase' = [phase EXCEPT ![l] = IF ok THEN "done" ELSE "quarantined"]
    /\ dirs' = IF ok \/ Mutation = "forget-failure" THEN dirs \ {uid[l]} ELSE dirs
    /\ UNCHANGED <<uid, recovering, stale>>

\* Close manager channels and retry residual directories on helper startup.
Restart ==
    /\ recovering' = TRUE
    /\ phase' = [l \in Leases |-> IF Held(l) /\ Mutation # "restore-live"
                                   THEN "draining" ELSE phase[l]]
    /\ UNCHANGED <<uid, dirs, stale>>

Resume ==
    /\ recovering
    /\ dirs = {}
    /\ recovering' = FALSE
    /\ UNCHANGED <<phase, uid, dirs, stale>>

\* A delayed request names the old channel even when the UID matches.
Request(sender, target) ==
    /\ phase[sender] \in {"done", "running"}
    /\ phase[target] = "running"
    /\ uid[sender] = uid[target]
    /\ sender = target \/ Mutation = "uid-only"
    /\ phase' = [phase EXCEPT ![target] = "draining"]
    /\ stale' = (stale \/ sender # target)
    /\ UNCHANGED <<uid, dirs, recovering>>

Next ==
    \/ Restart \/ Resume
    \/ \E l \in Leases :
         \/ \E s \in Slots : Reserve(l, s)
         \/ Commit(l) \/ Disconnect(l)
         \/ \E ok \in BOOLEAN : Drain(l, ok)
         \/ \E current \in Leases : Request(l, current)

Exclusive == \A a,b \in Leases : Held(a) /\ Held(b) /\ a # b => uid[a] # uid[b]
ReservedUntilClean == \A l \in Leases : Held(l) => uid[l] \in dirs
RestartFenced == recovering => \A l \in Leases : phase[l] \notin {"prepared", "running"}
CurrentLeaseOnly == ~stale
Spec == Init /\ [][Next]_vars
=========================================================================
