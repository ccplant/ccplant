-------------------- MODULE NetworkSandboxLifecycle --------------------
EXTENDS Naturals

CONSTANT Mutation
VARIABLES phase, requestedRevision, appliedRevision, enforced,
          untrustedStarted, ready, failed
vars == <<phase, requestedRevision, appliedRevision, enforced,
          untrustedStarted, ready, failed>>

Init ==
  /\ phase = "sidecar-starting"
  /\ requestedRevision = 1
  /\ appliedRevision = 0
  /\ enforced = FALSE
  /\ untrustedStarted = FALSE
  /\ ready = FALSE
  /\ failed = FALSE

RulesInstalled ==
  /\ phase = "sidecar-starting"
  /\ phase' = "policy-pending"
  /\ enforced' = FALSE
  /\ UNCHANGED <<requestedRevision, appliedRevision, untrustedStarted, ready, failed>>

ApplyPolicy ==
  /\ phase = "policy-pending"
  /\ phase' = "policy-applied"
  /\ appliedRevision' = IF Mutation = "stale-policy" THEN 0 ELSE requestedRevision
  /\ enforced' = TRUE
  /\ UNCHANGED <<requestedRevision, untrustedStarted, ready, failed>>

RejectPolicy ==
  /\ phase = "policy-pending"
  /\ phase' = IF Mutation = "ignore-failure" THEN "policy-applied" ELSE "error"
  /\ failed' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced, untrustedStarted, ready>>

StartUntrusted ==
  /\ phase = "policy-applied"
  /\ phase' = "untrusted-running"
  /\ untrustedStarted' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced, ready, failed>>

DeferredStart ==
  /\ Mutation = "deferred-start"
  /\ phase = "policy-pending"
  /\ phase' = "untrusted-running"
  /\ untrustedStarted' = TRUE
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced, ready, failed>>

PublishReady ==
  /\ phase = "untrusted-running"
  /\ ready' = TRUE
  /\ phase' = "ready"
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced, untrustedStarted, failed>>

EarlyReady ==
  /\ Mutation = "early-ready"
  /\ phase \in {"policy-pending", "policy-applied"}
  /\ ready' = TRUE
  /\ phase' = "ready"
  /\ UNCHANGED <<requestedRevision, appliedRevision, enforced, untrustedStarted, failed>>

Next == RulesInstalled \/ ApplyPolicy \/ RejectPolicy \/ StartUntrusted \/
        DeferredStart \/ PublishReady \/ EarlyReady
Spec == Init /\ [][Next]_vars

UntrustedRequiresCurrentPolicy ==
  untrustedStarted => enforced /\ appliedRevision = requestedRevision /\ ~failed
ReadyRequiresCurrentPolicy ==
  ready => untrustedStarted /\ enforced /\ appliedRevision = requestedRevision /\ ~failed
FailureNeverReady == failed => ~ready /\ ~untrustedStarted
=======================================================================
