------------------------ MODULE SlackIdentityPolicy ------------------------
EXTENDS Naturals, TLC

CONSTANT Broken

Members == {"allowed", "denied"}
Sessions == {"owner-session", "foreign-session"}
AllowedMembers == {"allowed"}
OwnerSessions == {"owner-session"}

VARIABLES personalEnabled, identityVerified, issued,
          issuedMember, issuedSession, policyViolationEver, optInViolationEver

vars == <<personalEnabled, identityVerified, issued,
          issuedMember, issuedSession, policyViolationEver, optInViolationEver>>

TypeOK ==
    /\ personalEnabled \in BOOLEAN
    /\ identityVerified \in BOOLEAN
    /\ issued \in BOOLEAN
    /\ issuedMember \in Members
    /\ issuedSession \in Sessions
    /\ policyViolationEver \in BOOLEAN
    /\ optInViolationEver \in BOOLEAN

Init ==
    /\ personalEnabled = FALSE
    /\ identityVerified = FALSE
    /\ issued = FALSE
    /\ issuedMember = "allowed"
    /\ issuedSession = "owner-session"
    /\ policyViolationEver = FALSE
    /\ optInViolationEver = FALSE

VerifyIdentity ==
    /\ ~identityVerified
    /\ identityVerified' = TRUE
    /\ UNCHANGED <<personalEnabled, issued, issuedMember,
                    issuedSession, policyViolationEver, optInViolationEver>>

RevokeIdentity ==
    /\ identityVerified
    /\ identityVerified' = FALSE
    /\ UNCHANGED <<personalEnabled, issued, issuedMember,
                    issuedSession, policyViolationEver, optInViolationEver>>

EnablePersonal ==
    /\ ~personalEnabled
    /\ (identityVerified \/ Broken = "enable-without-proof")
    /\ personalEnabled' = TRUE
    /\ optInViolationEver' = (optInViolationEver \/ ~identityVerified)
    /\ UNCHANGED <<identityVerified, issued, issuedMember,
                    issuedSession, policyViolationEver>>

CorrectGate(member, session) ==
    /\ member \in AllowedMembers
    /\ session \in OwnerSessions
    /\ ~personalEnabled \/ identityVerified

Gate(member, session) ==
    IF Broken = "basic-allowlist-bypass" /\ ~personalEnabled
       THEN session \in OwnerSessions
    ELSE IF Broken = "personal-proof-bypass" /\ personalEnabled
       THEN /\ member \in AllowedMembers
            /\ session \in OwnerSessions
    ELSE IF Broken = "owner-session-bypass"
       THEN /\ member \in AllowedMembers
            /\ ~personalEnabled \/ identityVerified
    ELSE CorrectGate(member, session)

Issue(member, session) ==
    /\ ~issued
    /\ Gate(member, session)
    /\ issued' = TRUE
    /\ issuedMember' = member
    /\ issuedSession' = session
    /\ policyViolationEver' = (policyViolationEver \/ ~CorrectGate(member, session))
    /\ UNCHANGED <<personalEnabled, identityVerified, optInViolationEver>>

Next ==
    \/ VerifyIdentity
    \/ RevokeIdentity
    \/ EnablePersonal
    \/ \E member \in Members, session \in Sessions: Issue(member, session)

Spec == Init /\ [][Next]_vars

ConfiguredIdentityPolicyIsPreserved == ~policyViolationEver
PersonalOptInRequiresVerifiedIdentity == ~optInViolationEver

=============================================================================
