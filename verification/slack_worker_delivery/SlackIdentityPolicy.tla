------------------------ MODULE SlackIdentityPolicy ------------------------
EXTENDS Naturals, TLC

CONSTANT Broken

Members == {"allowed", "denied"}
Sessions == {"owner-session", "foreign-session"}
AllowedMembers == {"allowed"}
OwnerSessions == {"owner-session"}

VARIABLES challengeRequired, identityVerified, issued,
          issuedMember, issuedSession, policyViolationEver

vars == <<challengeRequired, identityVerified, issued,
          issuedMember, issuedSession, policyViolationEver>>

TypeOK ==
    /\ challengeRequired \in BOOLEAN
    /\ identityVerified \in BOOLEAN
    /\ issued \in BOOLEAN
    /\ issuedMember \in Members
    /\ issuedSession \in Sessions
    /\ policyViolationEver \in BOOLEAN

Init ==
    /\ challengeRequired \in BOOLEAN
    /\ identityVerified = FALSE
    /\ issued = FALSE
    /\ issuedMember = "allowed"
    /\ issuedSession = "owner-session"
    /\ policyViolationEver = FALSE

VerifyIdentity ==
    /\ ~identityVerified
    /\ identityVerified' = TRUE
    /\ UNCHANGED <<challengeRequired, issued, issuedMember,
                    issuedSession, policyViolationEver>>

CorrectGate(member, session) ==
    /\ member \in AllowedMembers
    /\ session \in OwnerSessions
    /\ ~challengeRequired \/ identityVerified

Gate(member, session) ==
    IF Broken = "compat-allowlist-bypass" /\ ~challengeRequired
       THEN session \in OwnerSessions
    ELSE IF Broken = "strict-proof-bypass" /\ challengeRequired
       THEN /\ member \in AllowedMembers
            /\ session \in OwnerSessions
    ELSE IF Broken = "owner-session-bypass"
       THEN /\ member \in AllowedMembers
            /\ ~challengeRequired \/ identityVerified
    ELSE CorrectGate(member, session)

Issue(member, session) ==
    /\ ~issued
    /\ Gate(member, session)
    /\ issued' = TRUE
    /\ issuedMember' = member
    /\ issuedSession' = session
    /\ policyViolationEver' = (policyViolationEver \/ ~CorrectGate(member, session))
    /\ UNCHANGED <<challengeRequired, identityVerified>>

Next ==
    \/ VerifyIdentity
    \/ \E member \in Members, session \in Sessions: Issue(member, session)

Spec == Init /\ [][Next]_vars

ConfiguredIdentityPolicyIsPreserved == ~policyViolationEver

=============================================================================
