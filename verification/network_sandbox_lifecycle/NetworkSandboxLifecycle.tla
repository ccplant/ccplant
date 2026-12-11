-------------------- MODULE NetworkSandboxLifecycle --------------------
EXTENDS Naturals

CONSTANT Mutation
VARIABLES phase, requestedRevision, appliedRevision, enforced,
          fingerprintVerified, canaryVerified, canaryMatched,
          untrustedStarted, ready, failed
vars == <<phase, requestedRevision, appliedRevision, enforced,
          fingerprintVerified, canaryVerified, canaryMatched,
          untrustedStarted, ready, failed>>

Init ==
  /\ phase = "sidecar-starting"
  /\ requestedRevision = 1
  /\ appliedRevision = 0
  /\ enforced = FALSE
  /\ fingerprintVerified = FALSE
  /\ canaryVerified = FALSE
  /\ canaryMatched = FALSE
  /\ untrustedStarted = FALSE
  /\ ready = FALSE
  /\ failed = FALSE

RulesInstalled ==
  /\ phase = "sidecar-starting"
  /\ phase' = "policy-pending"
  /\ enforced' = FALSE
  /\ UNCHANGED <<requestedRevision, appliedRevision, fingerprintVerified,
                  canaryVerified, canaryMatched, untrustedStarted, ready, failed>>

ApplyPolicy ==
  /\ phase = "policy-pending"
  /\ phase' = "policy-applied"
  /\ appliedRevision' = IF Mutation = "stale-policy" THEN 0 ELSE requestedRevision
  /\ enforced' = TRUE
  /\ UNCHANGED <<requestedRevision, fingerprintVerified, canaryVerified, canaryMatched,
                  untrustedStarted, ready, failed>>

RejectPolicy ==
  /\ phase = "policy-pending"
  /\ phase' = IF Mutation = "ignore-failure" THEN "policy-applied" ELSE "error"
  /\ failed' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, ready>>

VerifyFingerprint ==
  /\ phase = "policy-applied"
  /\ phase' = "fingerprint-verified"
  /\ fingerprintVerified' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  canaryVerified, canaryMatched, untrustedStarted, ready, failed>>

RejectFingerprint ==
  /\ phase = "policy-applied"
  /\ phase' = "error"
  /\ failed' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, ready>>

ProbeCanary ==
  /\ phase = "fingerprint-verified"
  /\ phase' = "canary-verified"
  /\ canaryVerified' = TRUE
  /\ canaryMatched' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, untrustedStarted, ready, failed>>

RejectCanary ==
  /\ phase = "fingerprint-verified"
  /\ phase' = IF Mutation = "ignore-canary-failure" THEN "canary-verified" ELSE "error"
  /\ failed' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, ready>>

StartUntrusted ==
  /\ phase = "canary-verified"
  /\ phase' = "untrusted-running"
  /\ untrustedStarted' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, ready, failed>>

SkipFingerprint ==
  /\ Mutation = "skip-fingerprint"
  /\ phase = "policy-applied"
  /\ phase' = "canary-verified"
  /\ canaryVerified' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryMatched, untrustedStarted, ready, failed>>

SkipCanary ==
  /\ Mutation = "skip-canary"
  /\ phase = "fingerprint-verified"
  /\ phase' = "canary-verified"
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, ready, failed>>

AcceptInvertedCanary ==
  /\ Mutation = "accept-inverted-canary"
  /\ phase = "fingerprint-verified"
  /\ phase' = "canary-verified"
  /\ canaryVerified' = TRUE
  /\ canaryMatched' = FALSE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, untrustedStarted, ready, failed>>

DeferredStart ==
  /\ Mutation = "deferred-start"
  /\ phase = "policy-pending"
  /\ phase' = "untrusted-running"
  /\ untrustedStarted' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, ready, failed>>

PublishReady ==
  /\ phase = "untrusted-running"
  /\ ready' = TRUE
  /\ phase' = "ready"
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, failed>>

EarlyReady ==
  /\ Mutation = "early-ready"
  /\ phase \in {"policy-pending", "policy-applied", "fingerprint-verified", "canary-verified"}
  /\ ready' = TRUE
  /\ phase' = "ready"
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced,
                  fingerprintVerified, canaryVerified, canaryMatched, untrustedStarted, failed>>

Next == RulesInstalled \/ ApplyPolicy \/ RejectPolicy \/ VerifyFingerprint \/
        RejectFingerprint \/ ProbeCanary \/ RejectCanary \/ StartUntrusted \/
        SkipFingerprint \/ SkipCanary \/ AcceptInvertedCanary \/ DeferredStart \/ PublishReady \/ EarlyReady
Spec == Init /\ [][Next]_vars

UntrustedRequiresCurrentPolicy ==
  untrustedStarted => enforced /\ appliedRevision = requestedRevision /\
                      fingerprintVerified /\ canaryVerified /\ canaryMatched /\ ~failed
ReadyRequiresCurrentPolicy ==
  ready => untrustedStarted /\ enforced /\ appliedRevision = requestedRevision /\
           fingerprintVerified /\ canaryVerified /\ canaryMatched /\ ~failed
FailureNeverReady == failed => ~ready /\ ~untrustedStarted
=======================================================================
