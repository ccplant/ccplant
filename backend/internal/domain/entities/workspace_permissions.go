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
	result := slices.Clone(permissions)
	for _, permission := range WorkspacePermissions() {
		if slices.Contains(result, permission) {
			continue
		}
		if (permission == PermissionWorkspaceUse || permission == PermissionWorkspaceImport) && !slices.Contains(permissions, PermissionSessionCreate) &&
			!slices.Contains(permissions, PermissionAdmin) && !slices.Contains(permissions, "*") {
			continue
		}
		result = append(result, permission)
	}
	return result
}

func legacyWorkspacePermission(permission Permission) Permission {
	switch permission {
	case PermissionWorkspaceList, PermissionWorkspaceRead:
		return PermissionSessionRead
	case PermissionWorkspaceCreate, PermissionWorkspaceImport, PermissionWorkspaceUpdate, PermissionWorkspaceDelete, PermissionWorkspaceUse:
		return PermissionSessionCreate
	default:
		return ""
	}
}
