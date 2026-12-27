package entities

import "slices"

const (
	PermissionSettingsSecretList   Permission = "settings_secret:list"
	PermissionSettingsSecretCreate Permission = "settings_secret:create"
	PermissionSettingsSecretUpdate Permission = "settings_secret:update"
	PermissionSettingsSecretValues Permission = "settings_secret:update_values"
	PermissionSettingsSecretDelete Permission = "settings_secret:delete"
	PermissionSettingsSecretUse    Permission = "settings_secret:use"
)

func SettingsSecretPermissions() []Permission {
	return []Permission{PermissionSettingsSecretList, PermissionSettingsSecretCreate, PermissionSettingsSecretUpdate, PermissionSettingsSecretValues, PermissionSettingsSecretDelete, PermissionSettingsSecretUse}
}

func InheritLegacySettingsSecretPermissions(permissions []Permission, admin bool) []Permission {
	operations := SettingsSecretPermissions()
	result := slices.DeleteFunc(slices.Clone(permissions), func(p Permission) bool { return slices.Contains(operations, p) })
	if admin || slices.Contains(permissions, PermissionSessionRead) {
		result = append(result, PermissionSettingsSecretList)
	}
	if admin || slices.Contains(permissions, PermissionSessionCreate) {
		result = append(result, PermissionSettingsSecretCreate, PermissionSettingsSecretUpdate, PermissionSettingsSecretValues, PermissionSettingsSecretDelete, PermissionSettingsSecretUse)
	}
	return result
}
