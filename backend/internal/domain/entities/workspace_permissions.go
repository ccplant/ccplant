package entities

import "slices"

const (
	PermissionWorkspaceList   Permission = "workspace:list"
	PermissionWorkspaceRead   Permission = "workspace:read"
	PermissionWorkspaceCreate Permission = "workspace:create"
	PermissionWorkspaceImport Permission = "workspace:import"
	PermissionWorkspaceUpdate Permission = "workspace:update"
	PermissionWorkspaceDelete Permission = "workspace:delete"
	PermissionWorkspaceUse    Permission = "workspace:use"
)

func WorkspacePermissions() []Permission {
	return []Permission{PermissionWorkspaceList, PermissionWorkspaceRead, PermissionWorkspaceCreate, PermissionWorkspaceImport,
		PermissionWorkspaceUpdate, PermissionWorkspaceDelete, PermissionWorkspaceUse}
}

// Legacy workspace CRUD used the ownership check after authentication.
// Imports and session launches additionally required session creation rights.
func InheritLegacyWorkspacePermissions(permissions []Permission) []Permission {
	operations := WorkspacePermissions()
	// Pre-versioned strings must never extend the historical permission set.
	result := slices.DeleteFunc(slices.Clone(permissions), func(p Permission) bool { return slices.Contains(operations, p) })
	for _, permission := range operations {
		if (permission == PermissionWorkspaceUse || permission == PermissionWorkspaceImport) && !slices.Contains(permissions, PermissionSessionCreate) &&
			!slices.Contains(permissions, PermissionAdmin) && !slices.Contains(permissions, "*") {
			continue
		}
		result = append(result, permission)
	}
	return result
}
