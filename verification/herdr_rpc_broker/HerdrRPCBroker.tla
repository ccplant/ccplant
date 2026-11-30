--------------------------- MODULE HerdrRPCBroker ---------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Broken

Requests == 1..3
WireIDs == 1..3
NoRequest == 0

VARIABLES connection, nextID, phase, wireID, owner, delivered, canceled

vars == <<connection, nextID, phase, wireID, owner, delivered, canceled>>

Init ==
    /\ connection = "up"
    /\ nextID = 1
    /\ phase = [r \in Requests |-> "idle"]
    /\ wireID = [r \in Requests |-> 0]
    /\ owner = [id \in WireIDs |-> NoRequest]
    /\ delivered = [r \in Requests |-> NoRequest]
    /\ canceled = [r \in Requests |-> FALSE]

(* Call corresponds to herdrRPCBroker.Call while holding b.mu: it allocates an
   internal ID, installs pending[id], and writes one request to hc connect. *)
Call(r) ==
    /\ connection = "up"
    /\ phase[r] = "idle"
    /\ nextID \in WireIDs
    /\ LET id == IF Broken = "reuse-client-id" THEN 1 ELSE nextID IN
       /\ phase' = [phase EXCEPT ![r] = "waiting"]
       /\ wireID' = [wireID EXCEPT ![r] = id]
       /\ owner' = [owner EXCEPT ![id] = r]
       /\ nextID' = IF Broken = "reuse-client-id" THEN nextID ELSE nextID + 1
    /\ UNCHANGED <<connection, delivered, canceled>>

(* dispatchResponse looks up the rewritten ID, removes that pending entry, and
   sends the response only to the HTTP call that owns it. *)
Respond(source) ==
    /\ wireID[source] \in WireIDs
    /\ owner[wireID[source]] \in Requests
    /\ LET target == owner[wireID[source]] IN
       /\ phase' = [phase EXCEPT ![target] = "done"]
       /\ delivered' = [delivered EXCEPT ![target] = source]
       /\ owner' = [owner EXCEPT ![wireID[source]] = NoRequest]
    /\ UNCHANGED <<connection, nextID, wireID, canceled>>

(* The request-context branch removes its own pending entry before returning.
   cancel-keeps-owner models omitting that delete. *)
Cancel(r) ==
    /\ phase[r] = "waiting"
    /\ phase' = [phase EXCEPT ![r] = "canceled"]
    /\ canceled' = [canceled EXCEPT ![r] = TRUE]
    /\ owner' = IF Broken = "cancel-keeps-owner"
                THEN owner
                ELSE [owner EXCEPT ![wireID[r]] = NoRequest]
    /\ UNCHANGED <<connection, nextID, wireID, delivered>>

(* stopLocked fails every pending call before a later request may reconnect.
   strand-on-disconnect models leaving request 3 pending. *)
Disconnect ==
    /\ connection = "up"
    /\ connection' = "down"
    /\ phase' = [r \in Requests |->
          IF phase[r] = "waiting"
             /\ ~(Broken = "strand-on-disconnect" /\ r = 3)
          THEN "failed"
          ELSE phase[r]]
    /\ owner' = [id \in WireIDs |->
          IF Broken = "strand-on-disconnect" /\ owner[id] = 3
          THEN 3
          ELSE NoRequest]
    /\ UNCHANGED <<nextID, wireID, delivered, canceled>>

Reconnect ==
    /\ connection = "down"
    /\ connection' = "up"
    /\ UNCHANGED <<nextID, phase, wireID, owner, delivered, canceled>>

Next ==
    (\E r \in Requests : Call(r))
    \/ (\E r \in Requests : Respond(r))
    \/ (\E r \in Requests : Cancel(r))
    \/ Disconnect
    \/ Reconnect

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ connection \in {"up", "down"}
    /\ nextID \in 1..4
    /\ phase \in [Requests -> {"idle", "waiting", "done", "canceled", "failed"}]
    /\ wireID \in [Requests -> 0..3]
    /\ owner \in [WireIDs -> 0..3]
    /\ delivered \in [Requests -> 0..3]
    /\ canceled \in [Requests -> BOOLEAN]

UniquePendingIDs ==
    \A left, right \in Requests :
        left # right /\ phase[left] = "waiting" /\ phase[right] = "waiting"
        => wireID[left] # wireID[right]

CorrectRouting ==
    \A target \in Requests :
        delivered[target] = NoRequest \/ delivered[target] = target

CanceledCallsStayUndelivered ==
    \A r \in Requests : canceled[r] => delivered[r] = NoRequest

NoWaitingWhileDisconnected ==
    connection = "down" => \A r \in Requests : phase[r] # "waiting"

=============================================================================
