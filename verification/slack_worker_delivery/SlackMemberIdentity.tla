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

VARIABLES challenges, proofs, verified,
          issued, capOwner, capKey, capSession,
          foreignSettingsWriteEver, invalidVerificationEver,
          invalidResolutionEver, unauthorizedSessionEver

vars == <<challenges, proofs, verified,
          issued, capOwner, capKey, capSession,
          foreignSettingsWriteEver, invalidVerificationEver,
          invalidResolutionEver, unauthorizedSessionEver>>

TypeOK ==
    /\ challenges \subseteq Users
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
    /\ challenges = {}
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

(* The browser creates a challenge for its own CCPlant principal. It does not
   submit a Slack workspace/member claim. *)
BeginChallenge(caller, owner) ==
    /\ owner \notin challenges
    /\ (IF Broken = "foreign-settings-write" THEN TRUE ELSE caller = owner)
    /\ challenges' = challenges \cup {owner}
    /\ foreignSettingsWriteEver' = (foreignSettingsWriteEver \/ caller # owner)
    /\ UNCHANGED <<proofs, verified, issued, capOwner, capKey, capSession,
                    invalidVerificationEver, invalidResolutionEver,
                    unauthorizedSessionEver>>

(* The managed Slack worker obtains key from the authenticated DM event and
   combines it with the code's owner. *)
CompleteSlackChallenge(owner, key) ==
    /\ owner \in challenges
    /\ Pair(owner, key) \notin proofs
    /\ proofs' = proofs \cup {Pair(owner, key)}
    /\ UNCHANGED <<challenges, verified, issued, capOwner, capKey,
                    capSession, foreignSettingsWriteEver,
                    invalidVerificationEver, invalidResolutionEver,
                    unauthorizedSessionEver>>

CorrectVerifyGate(owner, key) ==
    /\ owner \in challenges
    /\ Pair(owner, key) \in proofs
    /\ OwnersFor(key, verified) = {}

VerifyGate(owner, key) ==
    IF Broken = "verify-without-proof"
       THEN /\ owner \in challenges
            /\ OwnersFor(key, verified) = {}
    ELSE IF Broken = "duplicate-verified-member"
       THEN /\ owner \in challenges
            /\ Pair(owner, key) \in proofs
    ELSE CorrectVerifyGate(owner, key)

Verify(owner, key) ==
    /\ Pair(owner, key) \notin verified
    /\ VerifyGate(owner, key)
    /\ verified' = verified \cup {Pair(owner, key)}
    /\ invalidVerificationEver' = (invalidVerificationEver \/
         owner \notin challenges \/
         Pair(owner, key) \notin proofs)
    /\ UNCHANGED <<challenges, proofs, issued, capOwner, capKey,
                    capSession, foreignSettingsWriteEver,
                    invalidResolutionEver, unauthorizedSessionEver>>

CorrectIdentityGate(key) ==
    /\ key \in SlackBotAllowedKeys
    /\ Cardinality(OwnersFor(key, verified)) = 1

ResolutionRelation(key) ==
    IF Broken = "unverified-member-resolution" \/ Broken = "ambiguous-member-resolution"
       THEN proofs
    ELSE IF Broken = "workspace-omission" /\ key = "wb:ma"
       THEN {pair \in verified: pair[2] = "wa:ma"}
    ELSE verified

ResolvedKey(key) ==
    IF Broken = "workspace-omission" /\ key = "wb:ma" THEN "wa:ma" ELSE key

ResolvedOwner(key) == CHOOSE user \in Users:
    Pair(user, ResolvedKey(key)) \in ResolutionRelation(key)

IssueGate(key, session) ==
    IF Broken = "unverified-member-resolution"
       THEN /\ Cardinality(OwnersFor(key, proofs)) = 1
            /\ session \in SessionAccess(ResolvedOwner(key))
    ELSE IF Broken = "ambiguous-member-resolution"
       THEN /\ Cardinality(OwnersFor(key, proofs)) > 1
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
    /\ UNCHANGED <<challenges, proofs, verified,
                    foreignSettingsWriteEver, invalidVerificationEver>>

Next ==
    \/ \E caller \in Users, owner \in Users:
          BeginChallenge(caller, owner)
    \/ \E owner \in Users, key \in Keys: CompleteSlackChallenge(owner, key)
    \/ \E owner \in Users, key \in Keys: Verify(owner, key)
    \/ \E key \in Keys, session \in Sessions: IssueSendIdentity(key, session)

Spec == Init /\ [][Next]_vars

SettingsAreSelfOwned == ~foreignSettingsWriteEver
VerificationRequiresChallengeAndSlackProof == ~invalidVerificationEver
VerifiedMemberIsUnique ==
    \A key \in Keys: Cardinality(OwnersFor(key, verified)) <= 1
ResolutionRequiresVerifiedAllowedWorkspaceMember == ~invalidResolutionEver
ResolutionPreservesSessionAuthorization == ~unauthorizedSessionEver

=============================================================================
