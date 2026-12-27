--------------------------- MODULE PersonalAPIKey ---------------------------
EXTENDS Naturals, TLC
CONSTANT Broken

People == {"alice", "bob"}
Operations == {"read", "issue", "revoke"}
Requests == {1, 2}
NoPending == [actor |-> "", request |-> 0, operation |-> "", generation |-> 0]
NoObservation == [actor |-> "", owner |-> "", issuedTo |-> "", permitted |-> "",
                  operation |-> "", request |-> 0, issuedRequest |-> 0,
                  before |-> 0, authorizedVersion |-> 0]
MaxVersion == 4
VARIABLES active, version, pending, observed

vars == <<active, version, pending, observed>>

Init ==
  /\ active = [owner \in People |-> FALSE]
  /\ version = [owner \in People |-> 0]
  /\ pending = NoPending
  /\ observed = NoObservation

Begin ==
  /\ pending = NoPending
  /\ \E actor \in People, request \in Requests, operation \in Operations :
       pending' = [actor |-> actor, request |-> request, operation |-> operation, generation |-> version[actor]]
  /\ UNCHANGED <<active, version, observed>>

Finish ==
  /\ pending # NoPending
  /\ \E requestActor \in People, request \in Requests, target \in People, operation \in Operations :
       LET authorized == /\ requestActor = pending.actor
                         /\ (Broken = "other-request" \/ request = pending.request)
                         /\ (Broken = "other-owner" \/ target = pending.actor)
                         /\ (Broken = "other-operation" \/ operation = pending.operation)
           current == (Broken = "stale-version" \/ version[target] = pending.generation)
           changes == (operation = "issue" /\ ~active[target])
                       \/ (operation = "revoke" /\ active[target])
       IN  /\ pending' = NoPending
           /\ IF authorized /\ current /\ changes /\ version[target] < MaxVersion
                 THEN /\ active' = [active EXCEPT ![target] = (operation = "issue")]
                      /\ version' = [version EXCEPT ![target] = @ + 1]
                      /\ observed' = [actor |-> requestActor, owner |-> target,
                                      issuedTo |-> pending.actor, permitted |-> pending.operation,
                                      operation |-> operation, request |-> request, issuedRequest |-> pending.request,
                                      before |-> version[target],
                                      authorizedVersion |-> pending.generation]
                 ELSE UNCHANGED <<active, version, observed>>

ConcurrentWrite ==
  /\ pending # NoPending
  /\ \E owner \in People :
       /\ version[owner] < MaxVersion
       /\ active' = [active EXCEPT ![owner] = ~@]
       /\ version' = [version EXCEPT ![owner] = @ + 1]
  /\ UNCHANGED <<pending, observed>>

Spec == Init /\ [][Begin \/ Finish \/ ConcurrentWrite]_vars

CommitUsesCurrentOwnerGrant ==
  observed = NoObservation \/
    /\ observed.actor = observed.issuedTo
    /\ observed.owner = observed.issuedTo
    /\ observed.request = observed.issuedRequest
    /\ observed.operation = observed.permitted
    /\ observed.before = observed.authorizedVersion

=============================================================================
