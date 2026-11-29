-------------------------- MODULE Notification --------------------------
EXTENDS Naturals

CONSTANT Broken
Notifications == {"a", "b"}
States == {"pending", "delivered", "failed", "clicked"}

VARIABLES state, delivered, clicked, failed, deliveryCount
vars == <<state, delivered, clicked, failed, deliveryCount>>

Init ==
  /\ state = [n \in Notifications |-> "pending"]
  /\ delivered = {}
  /\ clicked = {}
  /\ failed = {}
  /\ deliveryCount = [n \in Notifications |-> 0]

Deliver(n) ==
  /\ state[n] = "pending" \/ Broken = "retry"
  /\ state' = [state EXCEPT ![n] = "delivered"]
  /\ delivered' = delivered \cup {n}
  /\ deliveryCount' = [deliveryCount EXCEPT ![n] = @ + 1]
  /\ UNCHANGED <<clicked, failed>>

Fail(n) ==
  /\ state[n] = "pending" \/ Broken = "terminal"
  /\ state' = [state EXCEPT ![n] = "failed"]
  /\ failed' = failed \cup {n}
  /\ UNCHANGED <<delivered, clicked, deliveryCount>>

Click(n) ==
  /\ state[n] = "delivered" \/ Broken = "click-guard"
  /\ state' = [state EXCEPT ![n] = "clicked"]
  /\ clicked' = clicked \cup {n}
  /\ UNCHANGED <<delivered, failed, deliveryCount>>

Next == \E n \in Notifications: Deliver(n) \/ Fail(n) \/ Click(n)
Spec == Init /\ [][Next]_vars

KnownState == \A n \in Notifications: state[n] \in States
ClickAfterDelivery == clicked \subseteq delivered
MutuallyExclusive ==
  /\ delivered \cap failed = {}
  /\ clicked \cap failed = {}
AtMostOneDelivery == \A n \in Notifications: deliveryCount[n] <= 1
==========================================================================
