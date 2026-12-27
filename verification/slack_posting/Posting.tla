------------------------------ MODULE Posting ------------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES live, lease, phase, violation
vars == <<live, lease, phase, violation>>
Init == /\ live = TRUE /\ lease = TRUE /\ phase = "queued" /\ violation = FALSE
Revoke == /\ live /\ live' = FALSE /\ UNCHANGED <<lease, phase, violation>>
Expire == /\ lease /\ lease' = FALSE /\ UNCHANGED <<live, phase, violation>>
Use(op, next, needsLease) ==
  \E actor, target, request, purpose \in BOOLEAN :
    /\ (actor \/ Broken = "actor")
    /\ (target \/ Broken = "target")
    /\ (request \/ Broken = "request")
    /\ (purpose \/ Broken = "purpose")
    /\ (live \/ Broken = op)
    /\ (~needsLease \/ lease \/ Broken = "lease")
    /\ violation' = (violation \/ ~(actor /\ target /\ request /\ purpose /\ live /\ (~needsLease \/ lease)))
    /\ phase' = next
    /\ UNCHANGED <<live,lease>>
Next == \/ Revoke \/ Expire
        \/ Use("history",phase,FALSE)
        \/ Use("post",phase,FALSE)
        \/ (phase = "queued" /\ Use("claim","leased",FALSE))
        \/ (phase = "leased" /\ Use("dispatch","sent",TRUE))
        \/ (phase = "leased" /\ Use("retry","queued",TRUE))
        \/ (phase = "sent" /\ Use("commit","done",TRUE))
Spec == Init /\ [][Next]_vars
Authorized == ~violation
=============================================================================
