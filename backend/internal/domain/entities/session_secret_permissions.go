package entities

import "slices"

const (
	PermissionSessionSecretList        Permission = "session_secret:list"
	PermissionSessionSecretCreate      Permission = "session_secret:create"
	PermissionSessionSecretReauthorize Permission = "session_secret:reauthorize"
)

func SessionSecretPermissions() []Permission {
	return []Permission{PermissionSessionSecretList, PermissionSessionSecretCreate, PermissionSessionSecretReauthorize}
}

// Ignore previously inert strings in old records. Only the old route checks
// determine the operations inherited by a legacy credential.
func InheritLegacySessionSecretPermissions(perms []Permission, admin bool) []Permission {
	ops := SessionSecretPermissions()
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionSessionSecretList)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionSessionSecretCreate, PermissionSessionSecretReauthorize)
	}
	return out
}
