---
name: verify-github-team-authorization
description: Verify that GitHub exact and wildcard team mappings cannot manufacture membership, grant authority without authenticated GitHub evidence, or turn an empty match into access. Use whenever changing GitHubAuthProvider team discovery, configured team patterns, wildcard matching, team-role mapping, or allow_users_without_team behavior.
---

# Verify GitHub team authorization

The user-facing promise is: a configured team rule can translate an authenticated GitHub membership into local authority, but it cannot create membership or authority that GitHub did not report.

Run from the repository root:

```bash
verification/github_team_authorization/verify.sh
```

The command runs TLC 1.8.0 over every subset of a three-team universe, then runs the Go tests against the real filtering code. Java 21, mise, curl, and network access for the first TLC download are required; the pinned jar is cached outside the repository.

## Properties checked

- `SelectedTeamsHaveGitHubEvidence`: every selected exact or wildcard team came from the authenticated `/user/teams` response.
- `SelectedTeamsMatchConfiguredRules`: unconfigured teams cannot enter the authorization input.
- `GrantedAuthorityIsEvidenceBacked`: every team that contributes a role or permission has both GitHub evidence and a configured rule.
- `EmptyEvidenceFailsClosed`: no matched membership means denial unless `allow_users_without_team` is explicitly enabled.
- `WildcardOptimizationMatchesLegacy`: when GitHub's list and individual membership endpoints agree, filtering the complete list once produces the same exact-plus-wildcard memberships as the former merged path.

TLC explores all eight GitHub evidence sets and all reachable load, resolve, and authorize phases. `broken-injected-exact.cfg` deliberately adds a configured exact team without GitHub evidence; the runner requires TLC to reject it. For a new TLC failure, use `/statechart` to render the shortest counterexample. Do not weaken an invariant to make it pass.

## Code covered

- `backend/pkg/auth/github.go`: `authenticateUncached`, `getUserTeamsOptimized`, `getUserTeamsWithWildcard`, `configuredTeamPatterns`, `matchTeamPattern`, `mapUserPermissions`
- `backend/pkg/auth/github_test.go`: `TestGitHubAuthProvider_WildcardIntegration`, `TestGitHubAuthProvider_WildcardAuthorizationEvidenceBoundary`

The model treats GitHub's authenticated API response as the identity-provider trust anchor. It assumes the complete-list and individual-membership endpoints are consistent only for the legacy-equivalence property; incompleteness of the list can deny a legitimate user but cannot grant extra authority. TLS, token theft, GitHub compromise, HTTP response parsing, cache invalidation timing, configuration-file integrity, and local admin role assignment are outside the model.

## Keeping the model synchronized

Last synchronized against implementation commit `c37e43ddb7d8ff917a8eccdde98067e2df397d67`.

When a covered function changes, compare each trust-boundary step with the corresponding TLA+ action. Update the model and exhaustive Go test for intended behavior, rerun the verifier, and move the synchronization marker only after confirming the model still describes the implementation. Use `/maintain-formal-verification-skill` when covered code changed without rechecking it.
