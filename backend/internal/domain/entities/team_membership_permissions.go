package entities

import "slices"

const (
	PermissionMembershipRead   Permission = "team_membership:read"
	PermissionMembershipSync   Permission = "team_membership:sync"
	PermissionMembershipGrant  Permission = "team_membership:grant"
	PermissionMembershipRevoke Permission = "team_membership:revoke"
	PermissionMembershipRole   Permission = "team_membership:role"
)

func MembershipPermissions() []Permission {
	return []Permission{PermissionMembershipRead, PermissionMembershipSync, PermissionMembershipGrant, PermissionMembershipRevoke, PermissionMembershipRole}
}

// Only read and sync existed before v26. Inert strings never grant new operations.
func InheritLegacyMembershipPermissions(perms []Permission, admin bool) []Permission {
	ops := MembershipPermissions()
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionMembershipRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionMembershipSync)
	}
	return out
}

// Materialize interactive role defaults independently of named tokens.
func (u *User) refreshMembershipDefaults() {
	u.membershipDefaults = nil
	if u.namedAPIToken {
		return
	}
	if slices.Contains(u.permissions, PermissionSessionRead) {
		u.membershipDefaults = append(u.membershipDefaults, PermissionMembershipRead)
	}
	if slices.Contains(u.permissions, PermissionSessionCreate) {
		u.membershipDefaults = append(u.membershipDefaults, PermissionMembershipSync)
		if u.userType != UserTypeServiceAccount {
			u.membershipDefaults = append(u.membershipDefaults, PermissionMembershipGrant, PermissionMembershipRevoke, PermissionMembershipRole)
		}
	}
}
