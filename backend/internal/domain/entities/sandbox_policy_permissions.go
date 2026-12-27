package entities

import "slices"

const (
	PermissionSandboxPolicyList   Permission = "sandbox_policy:list"
	PermissionSandboxPolicyRead   Permission = "sandbox_policy:read"
	PermissionSandboxPolicyCreate Permission = "sandbox_policy:create"
	PermissionSandboxPolicyUpdate Permission = "sandbox_policy:update"
	PermissionSandboxPolicyAssign Permission = "sandbox_policy:assign"
)

func SandboxPolicyPermissions() []Permission {
	return append(SandboxPolicyV10Permissions(), PermissionSandboxPolicyDelete, PermissionSandboxPolicyTransfer)
}

func SandboxPolicyV10Permissions() []Permission {
	return []Permission{PermissionSandboxPolicyList, PermissionSandboxPolicyRead, PermissionSandboxPolicyCreate, PermissionSandboxPolicyUpdate, PermissionSandboxPolicyAssign}
}

// Only restore pre-v10 records. Delete and transfer already have their own v5 migration.
func InheritLegacySandboxPolicyPermissions(perms []Permission, admin bool) []Permission {
	operations := SandboxPolicyV10Permissions()
	result := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(operations, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		result = append(result, PermissionSandboxPolicyList, PermissionSandboxPolicyRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		result = append(result, PermissionSandboxPolicyCreate, PermissionSandboxPolicyUpdate, PermissionSandboxPolicyAssign)
	}
	return result
}
