---
name: verify-scope-authorization
description: Verify that KV shadow scope authorization requires evidence for the resolved scope and cannot change the enforced legacy decision.
---

# Verify scope authorization

Run `verification/scope_authorization/verify.sh` from the repository root. It uses TLC 1.8.0 and focused Go tests.

The finite model enumerates team and individual label presence, explicitly scoped and unresolved tokens, plus every combination of individual and team evidence, administrator status, and legacy decision. The verifier requires four deliberate policy regressions to fail: preferring a creator label over team ownership, accepting evidence from the wrong owner domain, allowing an unresolved scope, and enforcing the shadow decision.

Read TLC invariant failures in terms of the owner reference, supplied evidence, and enforced decision. See `/statechart` for presenting a counterexample. The Go tests exercise actual legacy label decoding, compatibility grants, and storage boundaries. The model treats alias matching as input evidence. Alias uniqueness, canonical scope IDs, membership freshness, database contents, and non-KV access paths require separate verification.

## Implementation correspondence

- `backend/internal/infrastructure/kvstore/scope_authorization.go`: `resolveLegacyScope` and `scopeAccess`
- `backend/internal/infrastructure/kvstore/authorization.go`: `authorizeRecord`
- `backend/internal/infrastructure/kvstore/authorization_test.go`: `TestScopeAuthorizationShadow` and encrypted store tests

This check was introduced against base commit `530988703ba453af731569d2f9d7ff80bc233b23` with the shadow implementation in the same patch. Update the coverage record after checking correspondence when the implementation changes.

The shadow check covers records with known ownership labels under the regular restricted KV path. When a label does not establish a scope, the shadow decision denies and logs an unresolved outcome while the legacy decision stays in effect. The discrepancy log includes a record fingerprint and flags for both decisions. Use those flags to distinguish unresolved ownership from a resolved policy difference.
