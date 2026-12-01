----------------------- MODULE SlackBotRouting -----------------------
EXTENDS FiniteSets, Naturals

CONSTANT Broken
VARIABLES phase, eventUser, chosen, deliveries, ambiguousConfig

vars == <<phase, eventUser, chosen, deliveries, ambiguousConfig>>

Bots == {"botA", "botB"}
Users == {"userA", "userB", "other"}
Allowed == [b \in Bots |-> IF b = "botA" THEN {"userA"} ELSE {"userB"}]
Eligible(user) == {b \in Bots : user \in Allowed[b]}

Init ==
    /\ phase = "ready"
    /\ eventUser = "other"
    /\ chosen = "none"
    /\ deliveries = {}
    /\ ambiguousConfig = "unchecked"

PickEvent(user) ==
    /\ phase = "ready"
    /\ user \in Users
    /\ phase' = "routing"
    /\ eventUser' = user
    /\ chosen' = "none"
    /\ deliveries' = {}
    /\ UNCHANGED ambiguousConfig

Route ==
    /\ phase = "routing"
    /\ phase' = "done"
    /\ IF Broken = "channel-only"
          THEN /\ chosen' = "botA"
               /\ deliveries' = {"botA"}
       ELSE IF Broken = "drop-second" /\ eventUser = "userB"
          THEN /\ chosen' = "none"
               /\ deliveries' = {}
       ELSE IF Broken = "duplicate-delivery" /\ Cardinality(Eligible(eventUser)) = 1
          THEN /\ chosen' = CHOOSE b \in Eligible(eventUser) : TRUE
               /\ deliveries' = Bots
       ELSE IF Cardinality(Eligible(eventUser)) = 1
          THEN /\ chosen' = CHOOSE b \in Eligible(eventUser) : TRUE
               /\ deliveries' = {chosen'}
          ELSE /\ chosen' = "none"
               /\ deliveries' = {}
    /\ UNCHANGED eventUser
    /\ UNCHANGED ambiguousConfig

Reset ==
    /\ phase = "done"
    /\ phase' = "ready"
    /\ chosen' = "none"
    /\ deliveries' = {}
    /\ UNCHANGED <<eventUser, ambiguousConfig>>

ValidateAmbiguousConfig ==
    /\ ambiguousConfig = "unchecked"
    /\ ambiguousConfig' = IF Broken = "accept-overlap" THEN "accepted" ELSE "rejected"
    /\ UNCHANGED <<phase, eventUser, chosen, deliveries>>

Next == (\E user \in Users : PickEvent(user)) \/ Route \/ Reset \/ ValidateAmbiguousConfig
Spec == Init /\ [][Next]_vars

KnownState == phase \in {"ready", "routing", "done"}
AtMostOneDelivery == Cardinality(deliveries) <= 1
NoWrongBot == chosen = "none" \/ chosen \in Eligible(eventUser)
NoUnmatchedDelivery == deliveries \subseteq Eligible(eventUser)
UniqueEligibleDelivered ==
    phase = "done" /\ Cardinality(Eligible(eventUser)) = 1 =>
        deliveries = Eligible(eventUser) /\ chosen \in Eligible(eventUser)
NoAmbiguousConfig == ambiguousConfig /= "accepted"
=====================================================================
