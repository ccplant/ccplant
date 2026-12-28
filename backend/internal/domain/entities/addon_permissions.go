package entities

import "slices"

const (
	PermissionAddonCatalogList    Permission = "addon_catalog:list"
	PermissionAddonExecute        Permission = "addon:execute"
	PermissionTeamAddonList       Permission = "team_addon:list"
	PermissionTeamAddonCreate     Permission = "team_addon:create"
	PermissionTeamAddonDiscover   Permission = "team_addon:discover"
	PermissionTeamAddonUpdate     Permission = "team_addon:update"
	PermissionTeamAddonDelete     Permission = "team_addon:delete"
	PermissionTeamAddonApprove    Permission = "team_addon:approve"
	PermissionSystemAddonList     Permission = "system_addon:list"
	PermissionSystemAddonCreate   Permission = "system_addon:create"
	PermissionSystemAddonDiscover Permission = "system_addon:discover"
	PermissionSystemAddonUpdate   Permission = "system_addon:update"
	PermissionSystemAddonDelete   Permission = "system_addon:delete"
	PermissionSystemAddonApprove  Permission = "system_addon:approve"
)

func AddonPermissions() []Permission {
	return []Permission{PermissionAddonCatalogList, PermissionAddonExecute, PermissionTeamAddonList, PermissionTeamAddonCreate, PermissionTeamAddonDiscover, PermissionTeamAddonUpdate, PermissionTeamAddonDelete, PermissionTeamAddonApprove, PermissionSystemAddonList, PermissionSystemAddonCreate, PermissionSystemAddonDiscover, PermissionSystemAddonUpdate, PermissionSystemAddonDelete, PermissionSystemAddonApprove}
}

func SystemAddonPermissions() []Permission {
	return []Permission{PermissionSystemAddonList, PermissionSystemAddonCreate, PermissionSystemAddonDiscover, PermissionSystemAddonUpdate, PermissionSystemAddonDelete, PermissionSystemAddonApprove}
}

// InheritLegacyAddonPermissions discards names that were inert before v22.
// Approval was part of both registration and update, never a standalone write.
func InheritLegacyAddonPermissions(input []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(AddonPermissions(), p) })
	if admin {
		return append(out, AddonPermissions()...)
	}
	if slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionAddonCatalogList, PermissionAddonExecute, PermissionTeamAddonList)
	}
	create, update := slices.Contains(input, PermissionSessionCreate), slices.Contains(input, PermissionSessionUpdate)
	if create {
		out = append(out, PermissionTeamAddonCreate, PermissionTeamAddonDiscover)
	}
	if update {
		out = append(out, PermissionTeamAddonUpdate)
	}
	if create || update {
		out = append(out, PermissionTeamAddonApprove)
	}
	if slices.Contains(input, PermissionSessionDelete) {
		out = append(out, PermissionTeamAddonDelete)
	}
	if slices.Contains(input, PermissionAdmin) {
		out = append(out, SystemAddonPermissions()...)
	}
	return out
}
