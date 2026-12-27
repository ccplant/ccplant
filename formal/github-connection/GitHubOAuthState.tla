---- MODULE GitHubOAuthState ----
EXTENDS Naturals, FiniteSets

CONSTANTS Callbacks, StateMode, RequireMode, RequireConsumption
VARIABLES state, checked, exchanged, callbackMode

Init ==
    /\ state = "available"
    /\ checked = {}
    /\ exchanged = {}
    /\ callbackMode \in [Callbacks -> {"login", "link"}]

Read(c) ==
    /\ state = "available"
    /\ c \notin checked
    /\ ~RequireMode \/ callbackMode[c] = StateMode
    /\ checked' = checked \cup {c}
    /\ UNCHANGED <<state, exchanged, callbackMode>>

RemoveState ==
    /\ state = "available"
    /\ state' = "unavailable"
    /\ UNCHANGED <<checked, exchanged, callbackMode>>

Exchange(c) ==
    /\ c \in checked \ exchanged
    /\ ~RequireConsumption \/ state = "available"
    /\ state' = "unavailable"
    /\ exchanged' = exchanged \cup {c}
    /\ UNCHANGED <<checked, callbackMode>>

Next == RemoveState \/ \E c \in Callbacks : Read(c) \/ Exchange(c)
Spec == Init /\ [][Next]_<<state, checked, exchanged, callbackMode>>

AtMostOneExchange == Cardinality(exchanged) <= 1
CorrectMode == \A c \in exchanged : callbackMode[c] = StateMode
====
