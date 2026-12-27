package entities

import "slices"

const (
	PermissionAPITokenIssue       Permission = "api_token:issue"
	PermissionAPITokenList        Permission = "api_token:list"
	PermissionAPITokenRead        Permission = "api_token:read"
	PermissionAPITokenRevoke      Permission = "api_token:revoke"
	PermissionAPITokenAdminIssue  Permission = "api_token:admin_issue"
	PermissionAPITokenAdminList   Permission = "api_token:admin_list"
	PermissionAPITokenAdminRevoke Permission = "api_token:admin_revoke"
)

func APITokenPermissions() []Permission {
	return []Permission{PermissionAPITokenIssue, PermissionAPITokenList, PermissionAPITokenRead, PermissionAPITokenRevoke, PermissionAPITokenAdminIssue, PermissionAPITokenAdminList, PermissionAPITokenAdminRevoke}
}

// DELETE historically required session:read, including for team creators.
func InheritLegacyAPITokenPermissions(perms []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(APITokenPermissions(), p) })
	if admin {
		return append(out, APITokenPermissions()...)
	}
	if slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionAPITokenIssue)
	}
	if slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionAPITokenList, PermissionAPITokenRead, PermissionAPITokenRevoke)
	}
	return out
}

// TokenDelegationCheck snapshots permission inputs before handlers can change
// the Echo user. A named administrator can only delegate explicit permissions.
func (u *User) TokenDelegationCheck() func(Permission) bool {
	frozen := *u
	frozen.roles = slices.Clone(u.roles)
	frozen.permissions = slices.Clone(u.permissions)
	frozen.profileDefaults = slices.Clone(u.profileDefaults)
	frozen.storageDefaults = slices.Clone(u.storageDefaults)
	frozen.userFileDefaults = slices.Clone(u.userFileDefaults)
	frozen.shareDefaults = slices.Clone(u.shareDefaults)
	return func(p Permission) bool {
		if p == "" || p == "*" || p == PermissionAdmin && !frozen.IsAdmin() {
			return false
		}
		return (!frozen.namedAPIToken || slices.Contains(frozen.permissions, p)) && frozen.HasPermission(p)
	}
}
