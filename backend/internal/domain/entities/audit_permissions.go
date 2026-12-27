package entities

import "slices"

const (
	PermissionAuditList            Permission = "audit_event:list"
	PermissionAuditRead            Permission = "audit_event:read"
	PermissionAuditExecutorList    Permission = "audit_event:executor_list"
	PermissionAuditExecutorRead    Permission = "audit_event:executor_read"
	PermissionAuditSensitive       Permission = "audit_event:sensitive"
	PermissionAuditRetentionRead   Permission = "audit_event:retention_read"
	PermissionAuditRetentionUpdate Permission = "audit_event:retention_update"
)

func AuditPermissions() []Permission {
	return []Permission{PermissionAuditList, PermissionAuditRead, PermissionAuditExecutorList, PermissionAuditExecutorRead, PermissionAuditSensitive, PermissionAuditRetentionRead, PermissionAuditRetentionUpdate}
}

// Only the historical admin capability allowed audit access. Retention
// management did not exist before v27 and is never inferred.
func InheritLegacyAuditPermissions(input []Permission) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(AuditPermissions(), p) })
	if slices.Contains(input, PermissionAdmin) {
		out = append(out, PermissionAuditList, PermissionAuditRead, PermissionAuditExecutorList, PermissionAuditExecutorRead, PermissionAuditSensitive)
	}
	return out
}
func (u *User) CanAdministerAudit() bool {
	return u.UserType() != UserTypeServiceAccount && (u.IsAdmin() || slices.Contains(u.permissions, PermissionAdmin))
}
