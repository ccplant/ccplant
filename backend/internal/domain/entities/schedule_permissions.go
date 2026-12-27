package entities

import "slices"

const (
	PermissionScheduleCreate     Permission = "schedule:create"
	PermissionScheduleTeamCreate Permission = "schedule:create_team"
	PermissionScheduleList       Permission = "schedule:list"
	PermissionScheduleRead       Permission = "schedule:read"
	PermissionScheduleUpdate     Permission = "schedule:update"
	PermissionScheduleDelete     Permission = "schedule:delete"
	PermissionScheduleTrigger    Permission = "schedule:trigger"
	PermissionScheduleHistory    Permission = "schedule:history"
)

func SchedulePermissions() []Permission {
	return []Permission{PermissionScheduleCreate, PermissionScheduleTeamCreate, PermissionScheduleList, PermissionScheduleRead, PermissionScheduleUpdate, PermissionScheduleDelete, PermissionScheduleTrigger, PermissionScheduleHistory}
}

// Only team creation previously depended on the generic session create permission.
func InheritLegacySchedulePermissions(input []Permission) []Permission {
	ops := SchedulePermissions()
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) })
	if !slices.Contains(input, PermissionSessionCreate) && !slices.Contains(input, "*") {
		ops = slices.DeleteFunc(ops, func(p Permission) bool { return p == PermissionScheduleTeamCreate })
	}
	return append(out, ops...)
}
