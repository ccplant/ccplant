package entities

import "slices"

const (
	PermissionOneTimeSecretList        Permission = "one_time_secret:list"
	PermissionOneTimeSecretCreate      Permission = "one_time_secret:create"
	PermissionOneTimeSecretReauthorize Permission = "one_time_secret:reauthorize"
)

func OneTimeSecretPermissions() []Permission {
	return []Permission{PermissionOneTimeSecretList, PermissionOneTimeSecretCreate, PermissionOneTimeSecretReauthorize}
}

// Before v7 the session-secret migration runs first. From v7 onward only
// explicit session_secret operations were effective, even for named admins.
func InheritLegacyOneTimeSecretPermissions(perms []Permission) []Permission {
	ops := OneTimeSecretPermissions()
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	return append(out, oneTimeOperations(perms)...)
}

func oneTimeOperations(perms []Permission) []Permission {
	var out []Permission
	if slices.Contains(perms, PermissionSessionSecretList) {
		out = append(out, PermissionOneTimeSecretList)
	}
	if slices.Contains(perms, PermissionSessionSecretCreate) {
		out = append(out, PermissionOneTimeSecretCreate)
	}
	if slices.Contains(perms, PermissionSessionSecretReauthorize) {
		out = append(out, PermissionOneTimeSecretReauthorize)
	}
	return out
}

// Resolve interactive and service roles at construction. MarkNamedAPIToken
// discards these defaults before an API token can be used.
func (u *User) refreshOneTimeDefaults() {
	if u.namedAPIToken {
		return
	}
	role := InheritLegacySessionSecretPermissions(u.permissions, false)
	for _, p := range SessionSecretPermissions() {
		if slices.Contains(u.permissions, p) {
			role = append(role, p)
		}
	}
	u.oneTimeDefaults = oneTimeOperations(role)
}
