package entities

import "slices"

const (
	PermissionSlackIdentityRead   Permission = "slack_identity:read"
	PermissionSlackIdentityLink   Permission = "slack_identity:link"
	PermissionSlackIdentityUnlink Permission = "slack_identity:unlink"
)

func SlackIdentityPermissions() []Permission {
	return []Permission{PermissionSlackIdentityRead, PermissionSlackIdentityLink, PermissionSlackIdentityUnlink}
}
func InheritLegacySlackIdentityPermissions(perms []Permission, admin bool) []Permission {
	ops := SlackIdentityPermissions()
	result := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		result = append(result, PermissionSlackIdentityRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		result = append(result, PermissionSlackIdentityLink, PermissionSlackIdentityUnlink)
	}
	return result
}

func DefaultInteractiveResourcePermissions() []Permission {
	return append(append(append(WorkspacePermissions(), SandboxPolicyPermissions()...), SlackIdentityPermissions()...), MemoryPermissions()...)
}
