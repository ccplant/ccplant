----------------------- MODULE SlackMemberIdentity -----------------------
EXTENDS Naturals, FiniteSets, TLC

CONSTANT Broken

Users == {"alice", "bob"}
Keys == {"wa:ma", "wa:mb", "wa:unknown", "wb:ma"}
Sessions == {"alice-session", "bob-session"}
NoUser == "none"

(* The SlackBot belongs to workspace wa and permits ma and mb to speak. *)
SlackBotAllowedKeys == {"wa:ma", "wa:mb"}

SessionAccess(user) ==
    IF user = "alice" THEN {"alice-session"} ELSE {"bob-session"}

Pair(user, key) == <<user, key>>
OwnersFor(key, relation) == {user \in Users: Pair(user, key) \in relation}

VARIABLES registrations, proofs, verified,
          issued, capOwner, capKey, capSession,
          foreignSettingsWriteEver, invalidVerificationEver,
          invalidResolutionEver, unauthorizedSessionEver

vars == <<registrations, proofs, verified,
          issued, capOwner, capKey, capSession,
          foreignSettingsWriteEver, invalidVerificationEver,
          invalidResolutionEver, unauthorizedSessionEver>>

TypeOK ==
    /\ registrations \subseteq (Users \X Keys)
    /\ proofs \subseteq (Users \X Keys)
    /\ verified \subseteq (Users \X Keys)
    /\ issued \in BOOLEAN
    /\ capOwner \in Users \cup {NoUser}
    /\ capKey \in Keys
    /\ capSession \in Sessions
    /\ foreignSettingsWriteEver \in BOOLEAN
    /\ invalidVerificationEver \in BOOLEAN
    /\ invalidResolutionEver \in BOOLEAN
    /\ unauthorizedSessionEver \in BOOLEAN

Init ==
    /\ registrations = {}
    /\ proofs = {}
    /\ verified = {}
    /\ issued = FALSE
    /\ capOwner = NoUser
    /\ capKey = "wa:unknown"
    /\ capSession = "alice-session"
    /\ foreignSettingsWriteEver = FALSE
    /\ invalidVerificationEver = FALSE
    /\ invalidResolutionEver = FALSE
    /\ unauthorizedSessionEver = FALSE

Register(caller, owner, key) ==
    /\ Pair(owner, key) \notin registrations
    /\ (IF Broken = "foreign-settings-write" THEN TRUE ELSE caller = owner)
    /\ registrations' = registrations \cup {Pair(owner, key)}
    /\ foreignSettingsWriteEver' = (foreignSettingsWriteEver \/ caller # owner)
    /\ UNCHANGED <<proofs, verified, issued, capOwner, capKey, capSession,
                    invalidVerificationEver, invalidResolutionEver,
                    unauthorizedSessionEver>>

(* Represents completing a challenge delivered through the claimed Slack identity. *)
CompleteSlackChallenge(owner, key) ==
    /\ Pair(owner, key) \in registrations
    /\ Pair(owner, key) \notin proofs
    /\ proofs' = proofs \cup {Pair(owner, key)}
    /\ UNCHANGED <<registrations, verified, issued, capOwner, capKey,
                    capSession, foreignSettingsWriteEver,
                    invalidVerificationEver, invalidResolutionEver,
                    unauthorizedSessionEver>>

CorrectVerifyGate(owner, key) ==
    /\ Pair(owner, key) \in registrations
    /\ Pair(owner, key) \in proofs
    /\ OwnersFor(key, verified) = {}

VerifyGate(owner, key) ==
    IF Broken = "verify-without-proof"
       THEN /\ Pair(owner, key) \in registrations
            /\ OwnersFor(key, verified) = {}
    ELSE IF Broken = "duplicate-verified-member"
       THEN /\ Pair(owner, key) \in registrations
            /\ Pair(owner, key) \in proofs
    ELSE CorrectVerifyGate(owner, key)

Verify(owner, key) ==
    /\ Pair(owner, key) \notin verified
    /\ VerifyGate(owner, key)
    /\ verified' = verified \cup {Pair(owner, key)}
    /\ invalidVerificationEver' = (invalidVerificationEver \/
         Pair(owner, key) \notin registrations \/
         Pair(owner, key) \notin proofs)
    /\ UNCHANGED <<registrations, proofs, issued, capOwner, capKey,
                    capSession, foreignSettingsWriteEver,
                    invalidResolutionEver, unauthorizedSessionEver>>

CorrectIdentityGate(key) ==
    /\ key \in SlackBotAllowedKeys
    /\ Cardinality(OwnersFor(key, verified)) = 1

ResolutionRelation(key) ==
    IF Broken = "unverified-member-resolution" \/ Broken = "ambiguous-member-resolution"
       THEN registrations
    ELSE IF Broken = "workspace-omission" /\ key = "wb:ma"
       THEN {pair \in verified: pair[2] = "wa:ma"}
    ELSE verified

ResolvedKey(key) ==
    IF Broken = "workspace-omission" /\ key = "wb:ma" THEN "wa:ma" ELSE key

ResolvedOwner(key) == CHOOSE user \in Users:
    Pair(user, ResolvedKey(key)) \in ResolutionRelation(key)

IssueGate(key, session) ==
    IF Broken = "unverified-member-resolution"
       THEN /\ Cardinality(OwnersFor(key, registrations)) = 1
            /\ session \in SessionAccess(ResolvedOwner(key))
    ELSE IF Broken = "ambiguous-member-resolution"
       THEN /\ Cardinality(OwnersFor(key, registrations)) > 1
            /\ session \in SessionAccess(ResolvedOwner(key))
    ELSE IF Broken = "workspace-omission"
       THEN /\ key = "wb:ma"
            /\ Cardinality(OwnersFor("wa:ma", verified)) = 1
            /\ session \in SessionAccess(ResolvedOwner(key))
    ELSE IF Broken = "allowlist-bypass"
       THEN /\ Cardinality(OwnersFor(key, verified)) = 1
            /\ session \in SessionAccess(ResolvedOwner(key))
    ELSE IF Broken = "session-authorization-bypass"
       THEN CorrectIdentityGate(key)
    ELSE /\ CorrectIdentityGate(key)
         /\ session \in SessionAccess(ResolvedOwner(key))

IssueSendIdentity(key, session) ==
    /\ ~issued
    /\ IssueGate(key, session)
    /\ issued' = TRUE
    /\ capOwner' = ResolvedOwner(key)
    /\ capKey' = key
    /\ capSession' = session
    /\ invalidResolutionEver' = (invalidResolutionEver \/ ~CorrectIdentityGate(key))
    /\ unauthorizedSessionEver' = (unauthorizedSessionEver \/
         session \notin SessionAccess(ResolvedOwner(key)))
    /\ UNCHANGED <<registrations, proofs, verified,
                    foreignSettingsWriteEver, invalidVerificationEver>>

Next ==
    \/ \E caller \in Users, owner \in Users, key \in Keys:
          Register(caller, owner, key)
    \/ \E owner \in Users, key \in Keys: CompleteSlackChallenge(owner, key)
    \/ \E owner \in Users, key \in Keys: Verify(owner, key)
    \/ \E key \in Keys, session \in Sessions: IssueSendIdentity(key, session)

Spec == Init /\ [][Next]_vars

SettingsAreSelfOwned == ~foreignSettingsWriteEver
VerificationRequiresRegistrationAndProof == ~invalidVerificationEver
VerifiedMemberIsUnique ==
    \A key \in Keys: Cardinality(OwnersFor(key, verified)) <= 1
ResolutionRequiresVerifiedAllowedWorkspaceMember == ~invalidResolutionEver
ResolutionPreservesSessionAuthorization == ~unauthorizedSessionEver

=============================================================================
