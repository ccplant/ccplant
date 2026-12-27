package entities

import "slices"

const (
	PermissionTeamList   Permission = "team:list"
	PermissionTeamRead   Permission = "team:read"
	PermissionTeamCreate Permission = "team:create"
	PermissionTeamRename Permission = "team:rename"
	PermissionTeamDelete Permission = "team:delete"
	PermissionTeamBind   Permission = "team:bind"
)

func TeamPermissions() []Permission {
	return []Permission{PermissionTeamList, PermissionTeamRead, PermissionTeamCreate, PermissionTeamRename, PermissionTeamDelete, PermissionTeamBind}
}

// Ignore formerly inert strings before mapping the six legacy route gates.
func InheritLegacyTeamPermissions(perms []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(TeamPermissions(), p) })
	if admin || slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionTeamList, PermissionTeamRead)
	}
	if admin || slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionTeamCreate, PermissionTeamRename, PermissionTeamDelete, PermissionTeamBind)
	}
	return out
}
