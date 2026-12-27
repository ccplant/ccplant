package entities

import "slices"

const (
	PermissionSystemSettingsRead   Permission = "system_settings:read"
	PermissionSystemSettingsList   Permission = "system_settings:list_versions"
	PermissionSystemSettingsUpdate Permission = "system_settings:update"
)

func SystemSettingsPermissions() []Permission {
	return []Permission{PermissionSystemSettingsRead, PermissionSystemSettingsList, PermissionSystemSettingsUpdate}
}

// Before v25 the route checked exactly PermissionAdmin or an admin role.
// Named local users only receive that role when PermissionAdmin is present.
func InheritLegacySystemSettingsPermissions(input []Permission) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(SystemSettingsPermissions(), p) })
	if slices.Contains(input, PermissionAdmin) {
		out = append(out, SystemSettingsPermissions()...)
	}
	return out
}
