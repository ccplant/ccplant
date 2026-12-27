---------------------------- MODULE LocalUser ----------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES actor, allowed, granted, changed, version, committed, retired, accepted
vars == <<actor, allowed, granted, changed, version, committed, retired, accepted>>
Init == /\ actor \in {"admin","self","other","team"}
        /\ allowed \in BOOLEAN
        /\ granted = FALSE /\ changed = FALSE /\ version = 0
        /\ committed = FALSE /\ retired = FALSE /\ accepted = FALSE
Acquire == /\ ~granted /\ ~retired /\ version = 0
           /\ actor = "admin" \/ Broken = "role"
           /\ allowed \/ Broken = "permission"
           /\ granted' = TRUE
           /\ UNCHANGED <<actor, allowed, changed, version, committed, retired, accepted>>
Substitute == /\ granted /\ changed' = TRUE
              /\ UNCHANGED <<actor, allowed, granted, version, committed, retired, accepted>>
ConcurrentWrite == /\ version < 2 /\ version' = version + 1
                   /\ retired' \in {retired, TRUE}
                   /\ UNCHANGED <<actor, allowed, granted, changed, committed, accepted>>
Commit == /\ granted
          /\ ~changed \/ Broken = "binding"
          /\ version = 0 \/ Broken = "cas"
          /\ committed' = TRUE
          /\ UNCHANGED <<actor, allowed, granted, changed, version, retired, accepted>>
Authenticate == /\ ~retired \/ Broken = "fallback"
                /\ accepted' = TRUE
                /\ UNCHANGED <<actor, allowed, granted, changed, version, committed, retired>>
Next == /\ ~committed /\ ~accepted
        /\ Acquire \/ Substitute \/ ConcurrentWrite \/ Commit \/ Authenticate
Spec == Init /\ [][Next]_vars
Role == granted => actor = "admin"
Operation == granted => allowed
Binding == committed => ~changed
Fence == committed => version = 0
NoFallback == accepted => ~retired
==========================================================================
