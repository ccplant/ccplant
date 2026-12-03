--------------------- MODULE SlackCustomIdentityTrust ---------------------
EXTENDS Naturals, Sequences, TLC

CONSTANT Broken

Users == {"alice", "bob"}
Connections == {"custom-a", "custom-b", "managed"}
CustomConnections == {"custom-a", "custom-b"}
Keys == {"wa:ma", "wb:ma"}
Slots == {"custom-a/wa:ma", "custom-a/wb:ma",
           "custom-b/wa:ma", "custom-b/wb:ma"}
Sessions == {"alice-session", "bob-session"}
NoUser == "none"

Slot(connection, key) == connection \o "/" \o key
AllowedKeys(connection) == IF connection \in CustomConnections THEN {"wa:ma"} ELSE {}
SessionAccess(user) ==
    IF user = "alice" THEN {"alice-session"} ELSE {"bob-session"}

VARIABLES owner, issued, capOwner, capConnection, capKey, capSession,
          foreignWriteEver, overwriteEver, invalidResolutionEver,
          unauthorizedSessionEver

vars == <<owner, issued, capOwner, capConnection, capKey, capSession,
          foreignWriteEver, overwriteEver, invalidResolutionEver,
          unauthorizedSessionEver>>

TypeOK ==
    /\ owner \in [Slots -> Users \cup {NoUser}]
    /\ issued \in BOOLEAN
    /\ capOwner \in Users \cup {NoUser}
    /\ capConnection \in Connections
    /\ capKey \in Keys
    /\ capSession \in Sessions
    /\ foreignWriteEver \in BOOLEAN
    /\ overwriteEver \in BOOLEAN
    /\ invalidResolutionEver \in BOOLEAN
    /\ unauthorizedSessionEver \in BOOLEAN

Init ==
    /\ owner = [slot \in Slots |-> NoUser]
    /\ issued = FALSE
    /\ capOwner = NoUser
    /\ capConnection = "managed"
    /\ capKey = "wa:ma"
    /\ capSession = "alice-session"
    /\ foreignWriteEver = FALSE
    /\ overwriteEver = FALSE
    /\ invalidResolutionEver = FALSE
    /\ unauthorizedSessionEver = FALSE

Register(caller, settingsOwner, slot) ==
    /\ (IF Broken = "overwrite-registration" THEN TRUE ELSE owner[slot] = NoUser)
    /\ (IF Broken = "foreign-settings-write" THEN TRUE ELSE caller = settingsOwner)
    /\ owner' = [owner EXCEPT ![slot] = settingsOwner]
    /\ foreignWriteEver' = (foreignWriteEver \/ caller # settingsOwner)
    /\ overwriteEver' = (overwriteEver \/ owner[slot] # NoUser)
    /\ UNCHANGED <<issued, capOwner, capConnection, capKey, capSession,
                    invalidResolutionEver, unauthorizedSessionEver>>

ExactOwner(connection, key) == owner[Slot(connection, key)]

ResolvedOwner(connection, key) ==
    IF Broken = "cross-connection-resolution" /\ connection = "custom-b"
       THEN ExactOwner("custom-a", key)
    ELSE IF Broken = "cross-workspace-resolution" /\ key = "wb:ma"
       THEN ExactOwner(connection, "wa:ma")
    ELSE IF Broken = "managed-connection-resolution" /\ connection = "managed"
       THEN ExactOwner("custom-a", key)
    ELSE ExactOwner(connection, key)

CorrectIdentityGate(connection, key) ==
    /\ connection \in CustomConnections
    /\ Slot(connection, key) \in Slots
    /\ ExactOwner(connection, key) # NoUser
    /\ key \in AllowedKeys(connection)

IssueGate(connection, key, session) ==
    IF Broken = "cross-connection-resolution"
       THEN /\ connection = "custom-b"
            /\ ExactOwner("custom-a", key) # NoUser
            /\ key \in AllowedKeys(connection)
            /\ session \in SessionAccess(ResolvedOwner(connection, key))
    ELSE IF Broken = "cross-workspace-resolution"
       THEN /\ connection \in CustomConnections
            /\ key = "wb:ma"
            /\ ExactOwner(connection, "wa:ma") # NoUser
            /\ session \in SessionAccess(ResolvedOwner(connection, key))
    ELSE IF Broken = "managed-connection-resolution"
       THEN /\ connection = "managed"
            /\ key = "wa:ma"
            /\ ExactOwner("custom-a", key) # NoUser
            /\ session \in SessionAccess(ResolvedOwner(connection, key))
    ELSE IF Broken = "session-authorization-bypass"
       THEN CorrectIdentityGate(connection, key)
    ELSE /\ CorrectIdentityGate(connection, key)
         /\ session \in SessionAccess(ResolvedOwner(connection, key))

Issue(connection, key, session) ==
    /\ ~issued
    /\ IssueGate(connection, key, session)
    /\ issued' = TRUE
    /\ capOwner' = ResolvedOwner(connection, key)
    /\ capConnection' = connection
    /\ capKey' = key
    /\ capSession' = session
    /\ invalidResolutionEver' =
         (invalidResolutionEver \/ ~CorrectIdentityGate(connection, key))
    /\ unauthorizedSessionEver' =
         (unauthorizedSessionEver \/
          session \notin SessionAccess(ResolvedOwner(connection, key)))
    /\ UNCHANGED <<owner, foreignWriteEver, overwriteEver>>

Next ==
    \/ \E caller \in Users, settingsOwner \in Users, slot \in Slots:
          Register(caller, settingsOwner, slot)
    \/ \E connection \in Connections, key \in Keys, session \in Sessions:
          Issue(connection, key, session)

Spec == Init /\ [][Next]_vars

SettingsAreSelfOwned == ~foreignWriteEver
RegistrationCannotBeOverwritten == ~overwriteEver
ManualTrustIsConnectionAndWorkspaceBound == ~invalidResolutionEver
ResolutionPreservesSessionAuthorization == ~unauthorizedSessionEver

=============================================================================
