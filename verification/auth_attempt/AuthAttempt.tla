--------------------------- MODULE AuthAttempt ---------------------------
EXTENDS Naturals
CONSTANT Broken, Provider
Attempts == {"a", "b"}
Workers == {1, 2}
Terminal == {"authorized", "denied", "failed", "cancelled"}
Live == {"starting", "waiting_for_user"}
Kinds == {"challenge", "authorized", "denied", "failed"}
Empty == "idle"
IdleRequest == [id |-> Empty, token |-> Empty, kind |-> Empty,
                observed |-> [status |-> Empty, busy |-> FALSE], late |-> FALSE, phase |-> "read"]
VARIABLES records, expired, requests, firstTerminal, wrongToken, lateClaim, unsafeSave
vars == <<records, expired, requests, firstTerminal, wrongToken, lateClaim, unsafeSave>>

Init ==
    /\ records = [id \in Attempts |-> [status |-> "starting", busy |-> FALSE]]
    /\ expired = {}
    /\ requests = [w \in Workers |-> IdleRequest]
    /\ firstTerminal = [id \in Attempts |-> Empty]
    /\ wrongToken = FALSE
    /\ lateClaim = FALSE
    /\ unsafeSave = FALSE

Write(id, status, busy) ==
    /\ records' = [records EXCEPT ![id] = [status |-> status, busy |-> busy]]
    /\ firstTerminal' = IF status \in Terminal /\ firstTerminal[id] = Empty
                        THEN [firstTerminal EXCEPT ![id] = status]
                        ELSE firstTerminal

Tick(id) ==
    /\ id \notin expired
    /\ expired' = expired \cup {id}
    /\ UNCHANGED <<records, requests, firstTerminal, wrongToken, lateClaim, unsafeSave>>

Finish(id, status) ==
    /\ (records[id].status \in Live /\ ~records[id].busy)
       \/ (Broken = "terminal" /\ records[id].status \in Terminal)
    /\ status = "cancelled" \/ id \in expired
    /\ Write(id, status, FALSE)
    /\ UNCHANGED <<expired, requests, wrongToken, lateClaim, unsafeSave>>

Read(w, id, token, kind) ==
    /\ requests[w].id = Empty
    /\ records[id].status \in Live
    /\ ~records[id].busy \/ Broken = "reservation"
    /\ token = id \/ Broken = "token"
    /\ kind # "challenge" \/ Provider = "antigravity" \/ records[id].status = "starting"
    /\ id \notin expired \/ Broken = "ttl"
    /\ requests' = [requests EXCEPT ![w] =
        [id |-> id, token |-> token, kind |-> kind, observed |-> records[id],
         late |-> id \in expired, phase |-> "read"]]
    /\ UNCHANGED <<records, expired, firstTerminal, wrongToken, lateClaim, unsafeSave>>

Commit(w) ==
    LET req == requests[w] IN
    /\ req.id # Empty
    /\ req.phase = "read"
    /\ expired' = expired
    /\ unsafeSave' = unsafeSave
    /\ IF req.observed # records[req.id] /\ Broken # "cas"
       THEN /\ requests' = [requests EXCEPT ![w] = IdleRequest]
            /\ UNCHANGED <<records, firstTerminal, wrongToken, lateClaim>>
       ELSE
         /\ wrongToken' = (wrongToken \/ (req.token # req.id))
         /\ lateClaim' = (lateClaim \/ (req.kind = "authorized" /\ req.late))
         /\ IF req.kind = "authorized"
            THEN /\ Write(req.id, req.observed.status, TRUE)
                 /\ requests' = [requests EXCEPT ![w].phase = "save"]
            ELSE /\ Write(req.id, IF req.kind = "challenge" THEN "waiting_for_user" ELSE req.kind, FALSE)
                 /\ requests' = [requests EXCEPT ![w] = IdleRequest]

Save(w, success) ==
    LET req == requests[w] IN
    /\ req.id # Empty
    /\ req.phase = "save"
    /\ unsafeSave' = (unsafeSave \/ ~records[req.id].busy \/ (records[req.id].status \in Terminal)
                    \/ (\E other \in Workers \ {w}:
                        requests[other].id = req.id /\ requests[other].phase # "read"))
    /\ requests' = [requests EXCEPT ![w].phase = IF success THEN "saved" ELSE "save-uncertain"]
    /\ IF ~success /\ Broken = "release-on-error"
       THEN Write(req.id, records[req.id].status, FALSE)
       ELSE UNCHANGED <<records, firstTerminal>>
    /\ UNCHANGED <<expired, wrongToken, lateClaim>>

Publish(w) ==
    LET req == requests[w] IN
    /\ req.phase = "saved"
    /\ records[req.id].busy
    /\ Write(req.id, "authorized", FALSE)
    /\ requests' = [requests EXCEPT ![w] = IdleRequest]
    /\ UNCHANGED <<expired, wrongToken, lateClaim, unsafeSave>>

LateStorageCommit(w) ==
    LET req == requests[w] IN
    /\ req.phase = "save-uncertain"
    /\ unsafeSave' = (unsafeSave \/ ~records[req.id].busy \/ (records[req.id].status \in Terminal))
    /\ requests' = [requests EXCEPT ![w].phase = "save-unconfirmed"]
    /\ UNCHANGED <<records, expired, firstTerminal, wrongToken, lateClaim>>

Next ==
    \/ \E id \in Attempts: Tick(id) \/ Finish(id, "cancelled") \/ Finish(id, "failed")
    \/ \E w \in Workers: Commit(w) \/ Save(w, TRUE) \/ Save(w, FALSE) \/ Publish(w) \/ LateStorageCommit(w)
    \/ \E w \in Workers, id \in Attempts, token \in Attempts, kind \in Kinds: Read(w, id, token, kind)

Spec == Init /\ [][Next]_vars
TerminalStable == \A id \in Attempts: firstTerminal[id] = Empty \/ records[id].status = firstTerminal[id]
TokenBinding == ~wrongToken
LiveAuthorization == ~lateClaim
ExclusiveSave == ~unsafeSave
=============================================================================
