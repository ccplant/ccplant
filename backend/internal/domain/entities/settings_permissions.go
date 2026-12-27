package entities

import "slices"

const (
	PermissionSettingsList   Permission = "settings:list"
	PermissionSettingsRead   Permission = "settings:read"
	PermissionSettingsWrite  Permission = "settings:write"
	PermissionSettingsDelete Permission = "settings:delete"
)

func SettingsPermissions() []Permission {
	return []Permission{PermissionSettingsList, PermissionSettingsRead, PermissionSettingsWrite, PermissionSettingsDelete}
}

// Pre-v28 writers accepted unknown strings. Derive rights exclusively from
// the permissions that the old routes actually checked.
func InheritLegacySettingsPermissions(perms []Permission, admin bool) []Permission {
	ops := SettingsPermissions()
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionSettingsList, PermissionSettingsRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionSettingsWrite, PermissionSettingsDelete)
	}
	return out
}
func (u *User) refreshSettingsDefaults() {
	defer u.refreshNotificationDefaults()
	if !u.namedAPIToken {
		u.settingsDefaults = InheritLegacySettingsPermissions(u.permissions, false)
	}
}
