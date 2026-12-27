package entities

import "slices"

const (
	PermissionShareCreate Permission = "session_share:create"
	PermissionShareUpdate Permission = "session_share:update"
	PermissionShareRead   Permission = "session_share:read"
	PermissionShareRevoke Permission = "session_share:revoke"
	PermissionShareView   Permission = "session_share:view"
	PermissionSharePrompt Permission = "session_share:prompt"
)

func SharePermissions() []Permission {
	return []Permission{PermissionShareCreate, PermissionShareUpdate, PermissionShareRead, PermissionShareRevoke, PermissionShareView, PermissionSharePrompt}
}

// The old settings GET required ownership but no session permission.
func shareDefaults(perms []Permission) []Permission {
	out := []Permission{PermissionShareRead}
	read := slices.Contains(perms, PermissionSessionRead)
	if read {
		out = append(out, PermissionShareView)
	}
	if slices.Contains(perms, PermissionSessionUpdate) {
		out = append(out, PermissionShareCreate, PermissionShareUpdate, PermissionShareRevoke)
		if read {
			out = append(out, PermissionSharePrompt)
		}
	}
	return out
}
func InheritLegacySharePermissions(perms []Permission) []Permission {
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(SharePermissions(), p) })
	return append(out, shareDefaults(perms)...)
}
func (u *User) refreshShareDefaults() {
	if !u.namedAPIToken {
		u.shareDefaults = shareDefaults(u.permissions)
	}
}
