package entities

import "slices"

const (
	PermissionCodexConfig   Permission = "codex_auth:config"
	PermissionCodexCreate   Permission = "codex_auth:create"
	PermissionCodexRead     Permission = "codex_auth:read"
	PermissionCodexCancel   Permission = "codex_auth:cancel"
	PermissionCodexExchange Permission = "codex_auth:exchange"
)

func CodexPermissions() []Permission {
	return []Permission{PermissionCodexConfig, PermissionCodexCreate, PermissionCodexRead, PermissionCodexCancel, PermissionCodexExchange}
}

// Start previously required credentials:write; polling, cancellation and
// latest-result exchange used session:create independently of that permission.
func InheritLegacyCodexPermissions(input []Permission) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(CodexPermissions(), p) })
	if slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionCodexConfig)
	}
	if slices.Contains(input, PermissionCredentialsWrite) {
		out = append(out, PermissionCodexCreate)
	}
	if slices.Contains(input, PermissionSessionCreate) {
		out = append(out, PermissionCodexRead, PermissionCodexCancel, PermissionCodexExchange)
	}
	return out
}
func (u *User) refreshCodexDefaults() {
	if !u.namedAPIToken {
		u.codexDefaults = InheritLegacyCodexPermissions(u.CredentialPermissions())
	}
}
