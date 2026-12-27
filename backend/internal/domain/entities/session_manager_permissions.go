package entities

import "slices"

const (
	PermissionSessionManagerAvailable Permission = "session_manager:available"
	PermissionSessionManagerRegister  Permission = "session_manager:register"
	PermissionSessionManagerList      Permission = "session_manager:list"
	PermissionSessionManagerRead      Permission = "session_manager:read"
	PermissionSessionManagerUpdate    Permission = "session_manager:update"
	PermissionSessionManagerDelete    Permission = "session_manager:delete"
	PermissionSessionManagerRotate    Permission = "session_manager:rotate"
	PermissionSessionManagerLogs      Permission = "session_manager:logs"
	PermissionSessionManagerRestart   Permission = "session_manager:restart"
	PermissionSessionManagerUpgrade   Permission = "session_manager:upgrade"
	PermissionSessionManagerAdminLogs Permission = "session_manager:admin_logs"
)

func SessionManagerPermissions() []Permission {
	return []Permission{PermissionSessionManagerAvailable, PermissionSessionManagerRegister, PermissionSessionManagerList, PermissionSessionManagerRead, PermissionSessionManagerUpdate, PermissionSessionManagerDelete, PermissionSessionManagerRotate, PermissionSessionManagerLogs, PermissionSessionManagerRestart, PermissionSessionManagerUpgrade, PermissionSessionManagerAdminLogs}
}

// Inert permission names stored before v31 cannot confer access.
func InheritLegacySessionManagerPermissions(input []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(SessionManagerPermissions(), p) })
	if admin {
		return append(out, SessionManagerPermissions()...)
	}
	if slices.Contains(input, PermissionSettingsList) {
		out = append(out, PermissionSessionManagerAvailable)
	}
	if slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionSessionManagerList, PermissionSessionManagerRead, PermissionSessionManagerLogs)
	}
	if slices.Contains(input, PermissionSessionCreate) {
		out = append(out, PermissionSessionManagerRegister, PermissionSessionManagerUpdate, PermissionSessionManagerDelete, PermissionSessionManagerRotate, PermissionSessionManagerRestart, PermissionSessionManagerUpgrade)
	}
	if slices.Contains(input, PermissionAdmin) {
		out = append(out, PermissionSessionManagerAdminLogs)
	}
	return out
}
