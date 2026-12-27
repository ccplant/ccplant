package entities

import "slices"

const (
	PermissionStorageList       Permission = "storage:list"
	PermissionStorageRead       Permission = "storage:read"
	PermissionStorageCreate     Permission = "storage:create"
	PermissionStorageUpdate     Permission = "storage:update"
	PermissionStorageDelete     Permission = "storage:delete"
	PermissionStorageFileList   Permission = "storage:file_list"
	PermissionStorageFileRead   Permission = "storage:file_read"
	PermissionStorageFilePut    Permission = "storage:file_put"
	PermissionStorageFileDelete Permission = "storage:file_delete"
	PermissionStorageAttach     Permission = "storage:attach"
)

func StoragePermissions() []Permission {
	return []Permission{PermissionStorageList, PermissionStorageRead, PermissionStorageCreate, PermissionStorageUpdate, PermissionStorageDelete, PermissionStorageFileList, PermissionStorageFileRead, PermissionStorageFilePut, PermissionStorageFileDelete, PermissionStorageAttach}
}

// InheritLegacyStoragePermissions discards previously unknown strings before
// translating the actual route permissions in pre-v11 records.
func InheritLegacyStoragePermissions(perms []Permission) []Permission {
	result := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(StoragePermissions(), p) })
	return append(result, storageDefaults(perms)...)
}
func storageDefaults(perms []Permission) []Permission {
	var result []Permission
	if slices.Contains(perms, PermissionSessionRead) {
		result = append(result, PermissionStorageList, PermissionStorageRead, PermissionStorageFileList, PermissionStorageFileRead)
	}
	if slices.Contains(perms, PermissionSessionCreate) {
		result = append(result, PermissionStorageCreate, PermissionStorageUpdate, PermissionStorageDelete, PermissionStorageFilePut, PermissionStorageFileDelete, PermissionStorageAttach)
	}
	return result
}
func (u *User) refreshStorageDefaults() {
	if !u.namedAPIToken {
		u.storageDefaults = storageDefaults(u.permissions)
	}
}
