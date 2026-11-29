-------------------------- MODULE SessionSecret --------------------------
EXTENDS Naturals, TLC

CONSTANT Mutation

Statuses == {"authorized", "consumed", "expired", "deleted"}

VARIABLES status, grants, disclosures, deleted

vars == <<status, grants, disclosures, deleted>>

Init ==
  /\ status = "authorized"
  /\ grants = 1
  /\ disclosures = 0
  /\ deleted = FALSE

Consume ==
  /\ IF Mutation = "no-cas"
        THEN status \in {"authorized", "consumed"}
        ELSE status = "authorized"
  /\ status' = "consumed"
  /\ disclosures' = disclosures + 1
  /\ UNCHANGED grants
  /\ UNCHANGED deleted

Expire ==
  /\ status = "authorized"
  /\ status' = "expired"
  /\ IF Mutation = "expired-disclosure"
        THEN disclosures' = disclosures + 1
        ELSE UNCHANGED disclosures
  /\ UNCHANGED grants
  /\ UNCHANGED deleted

Reauthorize ==
  /\ grants < 2
  /\ IF Mutation = "terminal-reauthorize"
        THEN status \in {"consumed", "expired", "deleted"}
        ELSE status = "consumed"
  /\ status' = "authorized"
  /\ grants' = grants + 1
  /\ UNCHANGED disclosures
  /\ UNCHANGED deleted

Delete ==
  /\ status \in Statuses \ {"deleted"}
  /\ status' = "deleted"
  /\ deleted' = TRUE
  /\ UNCHANGED <<grants, disclosures>>

Next == Consume \/ Expire \/ Reauthorize \/ Delete

Spec == Init /\ [][Next]_vars

AtMostOncePerAuthorization == disclosures <= grants
NoExpiredDisclosure == status = "expired" => disclosures < grants
DeleteIsTerminal == deleted => status = "deleted"
=============================================================================
