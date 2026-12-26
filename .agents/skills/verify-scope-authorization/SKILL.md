---
name: verify-scope-authorization
description: Verify exact scope grants and ownership resolution at the KV and application authorization boundaries.
---

# Verify scope authorization

Run `verification/scope_authorization/verify.sh` from the repository root. It uses TLC 1.8.0 and focused Go tests.

The finite model enumerates owner label presence, explicit token scopes, legacy untyped labels, and scope grants. It checks team owner precedence, rejection when a declared team owner is missing, isolation of typed tokens, and the requirement for a grant matching the target scope. Broken configurations exercise wrong owner precedence, missing team owner fallback, cross-domain grants, missing targets, and unconditional grants for scoped records. See `/statechart` for presenting a counterexample.

## Implementation correspondence

- `backend/pkg/authzscope/decision.go`: exact scope match and rejection of an empty target.
- `backend/internal/infrastructure/kvstore/scope_authorization.go`: ownership and compatibility grant projection.
- `backend/internal/infrastructure/kvstore/authorization.go`: enforcement for records with ownership metadata.
- `backend/pkg/auth/authz_context.go`, `backend/internal/domain/entities/user.go`: application resource checks.

The model assumes alias matching and administrator or delegation evidence are decided by the caller. Untyped records allow either historical owner domain. The KV boundary also has explicit compatibility paths for internal requests, unlabelled records, shared route reads and base settings reads. The model excludes those paths and does not establish alias uniqueness or membership freshness. The implementation moved from shadow to enforcement after base commit `5f3639b`.
