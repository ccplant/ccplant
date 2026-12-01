------------------------- MODULE SessionSecretRouting -------------------------
EXTENDS TLC, Integers, FiniteSets

CONSTANT Broken

Secrets == {"secret-a", "secret-b"}
Scopes == {"user-a", "team-b"}
Tokens == {0, 1}
Generations == {0, 1}
LiveStates == {"starting", "active", "running", "resuming"}
InactiveStates == {"suspended", "terminating"}
RouteStates == {"absent"} \cup LiveStates \cup InactiveStates
NoValue == "redacted"
Values == {"value-a", "value-b", NoValue}
ValueFor(secret) == IF secret = "secret-a" THEN "value-a" ELSE "value-b"

VARIABLES routeState, owner, generation, token, settingsScope,
          profileSecrets, capabilitySecrets, launchSnapshot,
          requestGeneration, requestToken, requestScope, requestSecret,
          response, metadataContainsValue, everDeleted

vars == <<routeState, owner, generation, token, settingsScope,
          profileSecrets, capabilitySecrets, launchSnapshot,
          requestGeneration, requestToken, requestScope, requestSecret,
          response, metadataContainsValue, everDeleted>>

Init ==
  /\ routeState = "absent"
  /\ owner = ""
  /\ generation = 0
  /\ token = 0
  /\ settingsScope = "user-a"
  /\ profileSecrets = {"secret-a"}
  /\ capabilitySecrets = {}
  /\ launchSnapshot = {}
  /\ requestGeneration = 0
  /\ requestToken = 0
  /\ requestScope = "user-a"
  /\ requestSecret = "secret-a"
  /\ response = NoValue
  /\ metadataContainsValue = FALSE
  /\ everDeleted = FALSE

Launch ==
  /\ routeState = "absent"
  /\ (~everDeleted \/ Broken = "resurrect")
  /\ routeState' = "starting"
  /\ owner' = "runtime-0"
  /\ generation' = 0
  /\ token' = 0
  /\ settingsScope' = "user-a"
  /\ launchSnapshot' = profileSecrets
  /\ capabilitySecrets' = profileSecrets
  /\ response' = NoValue
  /\ metadataContainsValue' = FALSE
  /\ UNCHANGED <<profileSecrets, requestGeneration, requestToken,
                  requestScope, requestSecret, everDeleted>>

RuntimeReady ==
  /\ routeState \in {"starting", "resuming"}
  /\ routeState' = "active"
  /\ UNCHANGED <<owner, generation, token, settingsScope, profileSecrets,
                  capabilitySecrets, launchSnapshot, requestGeneration,
                  requestToken, requestScope, requestSecret, response,
                  metadataContainsValue, everDeleted>>

EditProfile ==
  /\ profileSecrets' \in SUBSET Secrets
  /\ response' = NoValue
  /\ metadataContainsValue' = FALSE
  /\ UNCHANGED <<routeState, owner, generation, token, settingsScope,
                  capabilitySecrets, launchSnapshot, requestGeneration,
                  requestToken, requestScope, requestSecret, everDeleted>>

Suspend ==
  /\ routeState \in LiveStates
  /\ routeState' = "suspended"
  /\ response' = NoValue
  /\ metadataContainsValue' = FALSE
  /\ UNCHANGED <<owner, generation, token, settingsScope, profileSecrets,
                  capabilitySecrets, launchSnapshot, requestGeneration,
                  requestToken, requestScope, requestSecret, everDeleted>>

ResumeOrReplace ==
  /\ routeState = "suspended"
  /\ routeState' = "resuming"
  /\ owner' = "runtime-1"
  /\ generation' = 1 - generation
  /\ token' = 1 - token
  /\ launchSnapshot' = profileSecrets
  /\ capabilitySecrets' = IF Broken = "stale-capability"
                            THEN capabilitySecrets ELSE profileSecrets
  /\ response' = NoValue
  /\ metadataContainsValue' = FALSE
  /\ UNCHANGED <<settingsScope, profileSecrets, requestGeneration,
                  requestToken, requestScope, requestSecret, everDeleted>>

Delete ==
  /\ routeState # "absent"
  /\ routeState' = "absent"
  /\ owner' = ""
  /\ capabilitySecrets' = {}
  /\ launchSnapshot' = {}
  /\ response' = NoValue
  /\ metadataContainsValue' = FALSE
  /\ everDeleted' = TRUE
  /\ UNCHANGED <<generation, token, settingsScope, profileSecrets,
                  requestGeneration, requestToken, requestScope, requestSecret>>

Gate(reqToken, reqGeneration, reqScope, reqSecret, allowed) ==
  /\ (Broken = "token" \/ reqToken = token)
  /\ (Broken = "generation" \/ reqGeneration = generation)
  /\ reqScope = settingsScope
  /\ reqSecret \in allowed
  /\ (Broken = "inactive" \/ routeState \in LiveStates)
  /\ routeState # "absent"

GetSecret ==
  /\ requestToken' \in Tokens
  /\ requestGeneration' \in Generations
  /\ requestScope' \in Scopes
  /\ requestSecret' \in Secrets
  /\ capabilitySecrets' = IF Broken = "expand"
                            THEN capabilitySecrets \cup {requestSecret'}
                            ELSE capabilitySecrets
  /\ response' = IF Gate(requestToken', requestGeneration', requestScope',
                          requestSecret', capabilitySecrets')
                  THEN ValueFor(requestSecret') ELSE NoValue
  /\ metadataContainsValue' = FALSE
  /\ UNCHANGED <<routeState, owner, generation, token, settingsScope,
                  profileSecrets, launchSnapshot, everDeleted>>

ListSecrets ==
  /\ requestToken' \in Tokens
  /\ requestGeneration' \in Generations
  /\ requestScope' \in Scopes
  /\ requestSecret' \in Secrets
  /\ response' = NoValue
  /\ metadataContainsValue' = (Broken = "list-value" /\
       Gate(requestToken', requestGeneration', requestScope', requestSecret',
            capabilitySecrets))
  /\ UNCHANGED <<routeState, owner, generation, token, settingsScope,
                  profileSecrets, capabilitySecrets, launchSnapshot, everDeleted>>

Next == Launch \/ RuntimeReady \/ EditProfile \/ Suspend \/ ResumeOrReplace \/
        Delete \/ GetSecret \/ ListSecrets
Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ routeState \in RouteStates
  /\ owner \in {"", "runtime-0", "runtime-1"}
  /\ generation \in Generations
  /\ token \in Tokens
  /\ settingsScope \in Scopes
  /\ profileSecrets \subseteq Secrets
  /\ capabilitySecrets \subseteq Secrets
  /\ launchSnapshot \subseteq Secrets
  /\ response \in Values

RouteHasSingleOwner == (routeState = "absent") = (owner = "")
CapabilityIsLaunchSnapshot == capabilitySecrets = launchSnapshot
NoInactiveDisclosure == response = NoValue \/ routeState \in LiveStates
MetadataIsWriteOnly == ~metadataContainsValue
NoResurrection == everDeleted => routeState = "absent"
AuthorizedDisclosure == response = NoValue \/
  /\ routeState \in LiveStates
  /\ requestToken = token
  /\ requestGeneration = generation
  /\ requestScope = settingsScope
  /\ requestSecret \in launchSnapshot
  /\ response = ValueFor(requestSecret)

=============================================================================
