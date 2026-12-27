package entities

import "slices"

const (
	PermissionLocalUserCreate      Permission = "local_user:create"
	PermissionLocalUserRead        Permission = "local_user:read"
	PermissionLocalUserDelete      Permission = "local_user:delete"
	PermissionLocalUserSuspend     Permission = "local_user:suspend"
	PermissionLocalUserResume      Permission = "local_user:resume"
	PermissionLocalUserDeactivate  Permission = "local_user:deactivate"
	PermissionLocalUserTokenCreate Permission = "local_user:token_create"
	PermissionLocalUserTokenList   Permission = "local_user:token_list"
	PermissionLocalUserTokenDelete Permission = "local_user:token_delete"
	PermissionLocalUserList        Permission = "local_user:list"
	PermissionLocalUserUpdate      Permission = "local_user:update"
)

func LocalUserPermissions() []Permission {
	return []Permission{PermissionLocalUserCreate, PermissionLocalUserRead, PermissionLocalUserDelete, PermissionLocalUserSuspend, PermissionLocalUserResume, PermissionLocalUserDeactivate, PermissionLocalUserTokenCreate, PermissionLocalUserTokenList, PermissionLocalUserTokenDelete, PermissionLocalUserList, PermissionLocalUserUpdate}
}

// List and profile edits did not exist before v16.
func LegacyLocalUserAdminPermissions() []Permission {
	return []Permission{PermissionLocalUserCreate, PermissionLocalUserRead, PermissionLocalUserDelete, PermissionLocalUserSuspend, PermissionLocalUserResume, PermissionLocalUserDeactivate, PermissionLocalUserTokenCreate, PermissionLocalUserTokenList, PermissionLocalUserTokenDelete}
}
func StripLegacyLocalUserPermissions(perms []Permission) []Permission {
	ops := LocalUserPermissions()
	return slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
}
