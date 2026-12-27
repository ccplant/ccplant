package entities

import "slices"

const (
	PermissionSandboxDomainReadSession    Permission = "sandbox_domain:read_session"
	PermissionSandboxDomainReadPolicy     Permission = "sandbox_domain:read_policy"
	PermissionSandboxDomainReplaceIgnored Permission = "sandbox_domain:replace_ignored"
)

func SandboxDomainPermissions() []Permission {
	return []Permission{PermissionSandboxDomainReadSession, PermissionSandboxDomainReadPolicy, PermissionSandboxDomainReplaceIgnored}
}

func InheritLegacySandboxDomainPermissions(permissions []Permission, admin bool) []Permission {
	operations := SandboxDomainPermissions()
	result := slices.DeleteFunc(slices.Clone(permissions), func(permission Permission) bool {
		return slices.Contains(operations, permission)
	})
	if admin || slices.Contains(permissions, PermissionSessionRead) {
		result = append(result, PermissionSandboxDomainReadSession, PermissionSandboxDomainReadPolicy)
	}
	if admin || slices.Contains(permissions, PermissionSessionCreate) {
		result = append(result, PermissionSandboxDomainReplaceIgnored)
	}
	return result
}

func (u *User) SandboxDomainPermissions() []Permission {
	if u.namedAPIToken {
		return u.Permissions()
	}
	return InheritLegacySandboxDomainPermissions(u.Permissions(), u.IsAdmin())
}
