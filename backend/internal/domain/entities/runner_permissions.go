package entities

import "slices"

const (
	PermissionRunnerLogs      Permission = "session_runner:logs"
	PermissionRunnerList      Permission = "session_runner:list"
	PermissionRunnerAdminLogs Permission = "session_runner:admin_logs"
	PermissionRunnerDelete    Permission = "session_runner:delete"
)

func RunnerPermissions() []Permission {
	return []Permission{PermissionRunnerLogs, PermissionRunnerList, PermissionRunnerAdminLogs, PermissionRunnerDelete}
}

// Before v32 pool logs required session:read. Only the three admin routes
// accepted the admin capability alone. Ignore previously inert strings.
func InheritLegacyRunnerPermissions(input []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(RunnerPermissions(), p) })
	if admin || slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionRunnerLogs)
	}
	if admin || slices.Contains(input, PermissionAdmin) {
		out = append(out, RunnerPermissions()[1:]...)
	}
	return out
}

func (u *User) refreshRunnerDefaults() {
	u.runnerDefaults = nil
	if !u.namedAPIToken {
		for _, p := range InheritLegacyRunnerPermissions(u.permissions, false) {
			if slices.Contains(RunnerPermissions(), p) {
				u.runnerDefaults = append(u.runnerDefaults, p)
			}
		}
	}
}
