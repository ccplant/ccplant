package entities

import "slices"

const (
	PermissionScheduleCreate  Permission = "schedule:create"
	PermissionScheduleList    Permission = "schedule:list"
	PermissionScheduleRead    Permission = "schedule:read"
	PermissionScheduleUpdate  Permission = "schedule:update"
	PermissionScheduleDelete  Permission = "schedule:delete"
	PermissionScheduleTrigger Permission = "schedule:trigger"
	PermissionScheduleHistory Permission = "schedule:history"
)

func SchedulePermissions() []Permission {
	return []Permission{PermissionScheduleCreate, PermissionScheduleList, PermissionScheduleRead, PermissionScheduleUpdate, PermissionScheduleDelete, PermissionScheduleTrigger, PermissionScheduleHistory}
}

// The old module registered all six endpoints without a generic permission
// guard. History was included in reads. Ownership still applies to every row.
func InheritLegacySchedulePermissions(input []Permission) []Permission {
	ops := SchedulePermissions()
	return append(slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) }), ops...)
}
