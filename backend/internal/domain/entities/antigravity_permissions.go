package entities

import "slices"

const (
	PermissionAntigravityConfig Permission = "antigravity_auth:config"
	PermissionAntigravityCreate Permission = "antigravity_auth:create"
	PermissionAntigravityRead   Permission = "antigravity_auth:read"
	PermissionAntigravityCancel Permission = "antigravity_auth:cancel"
	PermissionAntigravityInput  Permission = "antigravity_auth:input"
)

func AntigravityPermissions() []Permission {
	return []Permission{PermissionAntigravityConfig, PermissionAntigravityCreate, PermissionAntigravityRead, PermissionAntigravityCancel, PermissionAntigravityInput}
}

// Start previously required credentials:write; polling, cancellation and
// input submission used session:create independently of that permission.
func InheritLegacyAntigravityPermissions(input []Permission) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(AntigravityPermissions(), p) })
	if slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionAntigravityConfig)
	}
	if slices.Contains(input, PermissionCredentialsWrite) {
		out = append(out, PermissionAntigravityCreate)
	}
	if slices.Contains(input, PermissionSessionCreate) {
		out = append(out, PermissionAntigravityRead, PermissionAntigravityCancel, PermissionAntigravityInput)
	}
	return out
}
func (u *User) refreshAntigravityDefaults() {
	if !u.namedAPIToken {
		u.antigravityDefaults = InheritLegacyAntigravityPermissions(u.CredentialPermissions())
	}
}
