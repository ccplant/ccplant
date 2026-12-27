---- MODULE GitHubBrokerLease ----
EXTENDS Naturals

CONSTANTS RequireLease, RequireConnection, RequireIdentity
VARIABLES phase, valid, observed, personal

Checks == {"lease", "connection", "identity"}
Order == <<"lease", "connection", "identity", "response">>
Required(c) ==
    CASE c = "lease" -> RequireLease
      [] c = "connection" -> RequireConnection
      [] c = "identity" -> personal /\ RequireIdentity

Init ==
    /\ phase = "request"
    /\ valid = [c \in Checks |-> TRUE]
    /\ observed = [c \in Checks |-> TRUE]
    /\ personal \in BOOLEAN

Start ==
    /\ phase = "request"
    /\ valid["lease"] /\ valid["connection"]
    /\ phase' = "provider"
    /\ UNCHANGED <<valid, observed, personal>>

Invalidate(c) ==
    /\ valid[c]
    /\ valid' = [valid EXCEPT ![c] = FALSE]
    /\ UNCHANGED <<phase, observed, personal>>

TokenReady ==
    /\ phase = "provider"
    /\ phase' = Order[1]
    /\ UNCHANGED <<valid, observed, personal>>

Validate(i) ==
    LET c == Order[i] IN
    /\ phase = c
    /\ observed' = [observed EXCEPT ![c] = valid[c]]
    /\ phase' = IF Required(c) /\ ~valid[c] THEN "denied" ELSE Order[i + 1]
    /\ UNCHANGED <<valid, personal>>

Return ==
    /\ phase = "response"
    /\ phase' = "returned"
    /\ UNCHANGED <<valid, observed, personal>>

Next == Start \/ TokenReady \/ Return
        \/ (\E c \in Checks : Invalidate(c))
        \/ (\E i \in 1..3 : Validate(i))
Spec == Init /\ [][Next]_<<phase, valid, observed, personal>>

LeaseStillValid == phase = "returned" => observed["lease"]
ConnectionStillValid == phase = "returned" => observed["connection"]
PersonalIdentityStillLinked == (phase = "returned" /\ personal) => observed["identity"]
====
