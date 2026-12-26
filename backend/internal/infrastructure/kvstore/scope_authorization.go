package kvstore

import "github.com/takutakahashi/agentapi-proxy/pkg/authzscope"

// legacyScopeRef identifies an owner in the format used by the stored record.
// The value may be an alias and cannot in general be reversed to a canonical ID.
type legacyScopeRef struct {
	owner      string
	domain     ownerDomain
	teamConfig bool
}

type ownerDomain uint8

const (
	ownerUnresolved ownerDomain = iota
	ownerIndividual
	ownerTeam
)

func resolveLegacyScope(labels map[string]string) legacyScopeRef {
	// Team records can also carry the creator's user label. Only the team
	// label establishes ownership in that case.
	for _, key := range teamOwnerLabels {
		if owner := labels[key]; owner != "" {
			return legacyScopeRef{
				owner: owner, domain: ownerTeam,
				teamConfig: key == "agentapi.proxy/team-id" && labels["agentapi.proxy/team-config"] == "true",
			}
		}
	}
	for _, key := range userOwnerLabels {
		if owner := labels[key]; owner != "" {
			return legacyScopeRef{owner: owner, domain: ownerIndividual}
		}
	}
	if owner := labels["agentapi.proxy/api-token-owner"]; owner != "" {
		switch labels["agentapi.proxy/api-token-scope"] {
		case "user":
			return legacyScopeRef{owner: owner, domain: ownerIndividual}
		case "team":
			return legacyScopeRef{owner: owner, domain: ownerTeam}
		}
	}
	// The remaining legacy labels can name either kind of owner. A match
	// against the current caller's memberships cannot establish ownership.
	return legacyScopeRef{}
}

// Legacy claims are projected onto the record's scope at the compatibility
// boundary. The resulting decision requires evidence for that scope.
func scopeAccess(principal authzscope.Principal, ref legacyScopeRef) (allowed, resolved bool) {
	switch ref.domain {
	case ownerIndividual:
		return identityMatches(ref.owner, principal.UserID) ||
			anyIdentityMatches(ref.owner, principal.DelegatedUserIDs), true
	case ownerTeam:
		return principal.Admin || anyIdentityMatches(ref.owner, principal.TeamIDs) ||
			(ref.teamConfig && matchesTeamConfigPrincipalLabel(ref.owner, principal.TeamIDs)), true
	default:
		return false, false
	}
}
