package authzscope

import "slices"

// ScopeID identifies an authorization boundary. Its zero value is invalid.
type ScopeID struct {
	key string
}

const ScopeSystem = "system"

// SystemScope is explicit ownership, never evidence of service authority.
func SystemScope() ScopeID { return scopeID(ScopeSystem, "global") }

func UserScope(id string) ScopeID               { return scopeID("user", id) }
func TeamScope(id string) ScopeID               { return scopeID("team", id) }
func PermissionScope(permission string) ScopeID { return scopeID("permission", permission) }
func RoleScope(role string) ScopeID             { return scopeID("role", role) }

func scopeID(domain, id string) ScopeID {
	if id == "" {
		return ScopeID{}
	}
	return ScopeID{key: domain + ":" + id}
}

// Allows checks for an exact grant to the target. Callers translate validated
// membership, delegation and operation-specific privileges into grants.
func Allows(target ScopeID, grants ...ScopeID) bool {
	return target != (ScopeID{}) && slices.Contains(grants, target)
}

// ResourceScope translates an existing ownership record into an opaque scope.
// Older personal resources have an empty scope field.
func ResourceScope(scope, userID, teamID string) ScopeID {
	switch scope {
	case ScopeSystem:
		if userID != "" || teamID != "" {
			return ScopeID{}
		}
		return SystemScope()
	case "", "user":
		return UserScope(userID)
	case "team":
		return TeamScope(teamID)
	default:
		return ScopeID{}
	}
}

// AllowsTeamMembership checks only the supplied membership evidence.
func AllowsTeamMembership(teamID string, memberships []string) bool {
	target := TeamScope(teamID)
	for _, memberOf := range memberships {
		if Allows(target, TeamScope(memberOf)) {
			return true
		}
	}
	return false
}
