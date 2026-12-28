-------------------------- MODULE SessionSecret --------------------------
EXTENDS Naturals, TLC

CONSTANT Mutation

Statuses == {"authorized", "consumed", "expired", "deleted"}

\* Between issue and use a grant can lose any subset of these facts.
Gates == {"request", "purpose", "session", "generation", "owner", "lease", "permission", "secretID", "revision", "deadline"}
VARIABLES status, grants, disclosures, deleted, lost, unauthorized

vars == <<status, grants, disclosures, deleted, lost, unauthorized>>

Init ==
  /\ status = "authorized"
  /\ grants = 1
  /\ disclosures = 0
  /\ deleted = FALSE

  /\ lost = {}
  /\ unauthorized = FALSE

Invalidate ==
  /\ \E gate \in Gates : lost' = lost \cup {gate}
  /\ UNCHANGED <<status, grants, disclosures, deleted, unauthorized>>

Commit ==
  /\ lost \subseteq {Mutation}
  /\ unauthorized' = (lost # {})
  /\ UNCHANGED lost

Consume ==
  /\ Commit
  /\ IF Mutation = "no-cas"
        THEN status \in {"authorized", "consumed"}
        ELSE status = "authorized"
  /\ status' = "consumed"
  /\ disclosures' = disclosures + 1
  /\ UNCHANGED grants
  /\ UNCHANGED deleted

Expire ==
  /\ UNCHANGED <<lost, unauthorized>>
  /\ status = "authorized"
  /\ status' = "expired"
  /\ IF Mutation = "expired-disclosure"
        THEN disclosures' = disclosures + 1
        ELSE UNCHANGED disclosures
  /\ UNCHANGED grants
  /\ UNCHANGED deleted

Reauthorize ==
  /\ Commit
  /\ grants < 2
  /\ IF Mutation = "terminal-reauthorize"
        THEN status \in {"consumed", "expired", "deleted"}
        ELSE status \in {"consumed","expired"}
  /\ status' = "authorized"
  /\ grants' = grants + 1
  /\ UNCHANGED disclosures
  /\ UNCHANGED deleted

Delete ==
  /\ UNCHANGED <<lost, unauthorized>>
  /\ status \in Statuses \ {"deleted"}
  /\ status' = "deleted"
  /\ deleted' = TRUE
  /\ UNCHANGED <<grants, disclosures>>

GrantIsCurrent == ~unauthorized
Next == Invalidate \/ Consume \/ Expire \/ Reauthorize \/ Delete

Spec == Init /\ [][Next]_vars

AtMostOncePerAuthorization == disclosures <= grants
NoExpiredDisclosure == status = "expired" => disclosures < grants
DeleteIsTerminal == deleted => status = "deleted"
=============================================================================
