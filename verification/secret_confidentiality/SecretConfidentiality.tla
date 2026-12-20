---------------------- MODULE SecretConfidentiality ----------------------
EXTENDS Naturals, TLC

CONSTANTS NoSecret, SecretA, SecretB, Redacted

VARIABLES storedA, storedB, expectedA, expectedB,
          responseA, responseB, disclosureAllowed, profileUsesSettingsSecret

vars == <<storedA, storedB, expectedA, expectedB,
          responseA, responseB, disclosureAllowed, profileUsesSettingsSecret>>

Init ==
  /\ storedA = SecretA
  /\ storedB = SecretB
  /\ expectedA = SecretA
  /\ expectedB = SecretB
  /\ responseA = Redacted
  /\ responseB = Redacted
  /\ disclosureAllowed = FALSE
  /\ profileUsesSettingsSecret = FALSE

Read ==
  /\ responseA' = Redacted
  /\ responseB' = Redacted
  /\ disclosureAllowed' = FALSE
  /\ UNCHANGED <<storedA, storedB, expectedA, expectedB, profileUsesSettingsSecret>>

UpdateOmitted ==
  /\ UNCHANGED <<storedA, storedB, expectedA, expectedB, profileUsesSettingsSecret>>
  /\ responseA' = Redacted
  /\ responseB' = Redacted
  /\ disclosureAllowed' = FALSE

MigrateProfile ==
  /\ ~profileUsesSettingsSecret
  /\ profileUsesSettingsSecret' = TRUE
  /\ UNCHANGED <<storedA, storedB, expectedA, expectedB>>
  /\ responseA' = Redacted
  /\ responseB' = Redacted
  /\ disclosureAllowed' = FALSE

UpdateProvided ==
  /\ storedA' = SecretB
  /\ storedB' = SecretA
  /\ expectedA' = SecretB
  /\ expectedB' = SecretA
  /\ responseA' = Redacted
  /\ responseB' = Redacted
  /\ disclosureAllowed' = FALSE
  /\ UNCHANGED profileUsesSettingsSecret

Rotate ==
  /\ storedA' = SecretB
  /\ storedB' = SecretA
  /\ expectedA' = SecretB
  /\ expectedB' = SecretA
  /\ responseA' = SecretB
  /\ responseB' = SecretA
  /\ disclosureAllowed' = TRUE
  /\ UNCHANGED profileUsesSettingsSecret

Next == Read \/ UpdateOmitted \/ UpdateProvided \/ MigrateProfile \/ Rotate

Spec == Init /\ [][Next]_vars

StoredSecretPreserved ==
  /\ storedA = expectedA
  /\ storedB = expectedB

ReadResponsesAreSecretIndependent ==
  disclosureAllowed \/ responseA = responseB

SecretsAreWriteOnly ==
  disclosureAllowed \/
    /\ responseA \notin {SecretA, SecretB}
    /\ responseB \notin {SecretA, SecretB}

=============================================================================
