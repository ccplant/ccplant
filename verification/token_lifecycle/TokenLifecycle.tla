-------------------------- MODULE TokenLifecycle --------------------------
EXTENDS Naturals

(*
Implementation map:
  Authenticate/FinishAuthentication:
    internal/infrastructure/services/simple_auth_service.go ValidateAPIKey
  Revoke/FinishRevoke:
    internal/usecases/api_token/api_token.go DeleteAPITokenUseCase.Execute and
    SimpleAuthService.RevokeAPIToken
  Tick/expiration guard:
    entities APIToken.IsExpiredAt, SessionShare.IsExpiredAt, and
    pkg/executiontoken.VerifyExecutionToken
  Reconcile:
    SimpleAuthService.ReconcileAPITokens
*)
CONSTANT Broken
VARIABLES now, stored, cached, auth, authAt, revoke, accepted, deletedEver

vars == <<now, stored, cached, auth, authAt, revoke, accepted, deletedEver>>

Init ==
    /\ now = 0
    /\ stored = TRUE
    /\ cached = TRUE
    /\ auth = "idle"
    /\ authAt = 0
    /\ revoke = "idle"
    /\ accepted = FALSE
    /\ deletedEver = FALSE

NotExpired == IF Broken = "expiry-boundary" THEN now <= 1 ELSE now < 1

BeginAuthentication ==
    /\ auth = "idle"
    /\ cached
    /\ NotExpired
    /\ revoke /= "done"
    /\ auth' = "admitted"
    /\ authAt' = now
    /\ UNCHANGED <<now, stored, cached, revoke, accepted, deletedEver>>

FinishAuthentication ==
    /\ auth = "admitted"
    /\ auth' = "done"
    /\ accepted' = (accepted \/ revoke = "done")
    /\ UNCHANGED <<now, stored, cached, authAt, revoke, deletedEver>>

Tick ==
    /\ now = 0
    /\ now' = 1
    /\ UNCHANGED <<stored, cached, auth, authAt, revoke, accepted, deletedEver>>

BeginRevoke ==
    /\ revoke = "idle"
    /\ stored' = FALSE
    /\ deletedEver' = TRUE
    /\ revoke' = "deleting"
    /\ accepted' = FALSE
    /\ UNCHANGED <<now, cached, auth, authAt>>

FinishRevoke ==
    /\ revoke = "deleting"
    /\ auth /= "admitted" \/ Broken = "revoke-no-drain"
    /\ cached' = FALSE
    /\ revoke' = "done"
    /\ UNCHANGED <<now, stored, auth, authAt, accepted, deletedEver>>

Reconcile ==
    /\ cached' = IF Broken = "revive-after-delete" THEN TRUE ELSE stored
    /\ UNCHANGED <<now, stored, auth, authAt, revoke, accepted, deletedEver>>

Next == BeginAuthentication \/ FinishAuthentication \/ Tick \/ BeginRevoke
        \/ FinishRevoke \/ Reconcile
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ now \in 0..1
    /\ auth \in {"idle", "admitted", "done"}
    /\ authAt \in 0..1
    /\ revoke \in {"idle", "deleting", "done"}

ExpiredCannotBeAdmitted == auth = "admitted" => authAt < 1
NoSuccessAfterRevoke == ~accepted
DeletedNeverRevives == revoke = "done" => ~cached
=============================================================================
