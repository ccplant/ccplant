package entities

import "slices"

const (
	PermissionUserFileList   Permission = "user_file:list"
	PermissionUserFileRead   Permission = "user_file:read"
	PermissionUserFileCreate Permission = "user_file:create"
	PermissionUserFileUpdate Permission = "user_file:update"
	PermissionUserFileDelete Permission = "user_file:delete"
	PermissionUserFileUse    Permission = "user_file:use"
)

func UserFilePermissions() []Permission {
	return []Permission{PermissionUserFileList, PermissionUserFileRead, PermissionUserFileCreate, PermissionUserFileUpdate, PermissionUserFileDelete, PermissionUserFileUse}
}

// Pre-v12 writers accepted unknown strings. Derive rights exclusively from
// the permissions that the old routes actually checked.
func InheritLegacyUserFilePermissions(perms []Permission, admin bool) []Permission {
	ops := UserFilePermissions()
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionUserFileList, PermissionUserFileRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionUserFileCreate, PermissionUserFileUpdate, PermissionUserFileDelete, PermissionUserFileUse)
	}
	return out
}
func (u *User) refreshUserFileDefaults() {
	if !u.namedAPIToken {
		u.userFileDefaults = InheritLegacyUserFilePermissions(u.permissions, false)
	}
}
