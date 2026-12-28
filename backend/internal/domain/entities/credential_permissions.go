package entities

import "slices"

const (
	PermissionCredentialsRead   Permission = "credentials:read"
	PermissionCredentialsWrite  Permission = "credentials:write"
	PermissionCredentialsDelete Permission = "credentials:delete"
	PermissionCredentialsUse    Permission = "credentials:use"
	PermissionCredentialsList   Permission = "credentials:list"
)

func CredentialPermissions() []Permission {
	return []Permission{PermissionCredentialsRead, PermissionCredentialsWrite, PermissionCredentialsDelete, PermissionCredentialsUse, PermissionCredentialsList}
}

func InheritLegacyCredentialPermissions(input []Permission, admin bool) []Permission {
	ops := CredentialPermissions()
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionCredentialsRead, PermissionCredentialsList)
	}
	if admin || slices.Contains(input, PermissionSessionCreate) {
		out = append(out, PermissionCredentialsWrite, PermissionCredentialsDelete, PermissionCredentialsUse)
	}
	return out
}

func (u *User) CredentialPermissions() []Permission {
	if u.namedAPIToken {
		return u.Permissions()
	}
	return InheritLegacyCredentialPermissions(u.Permissions(), u.IsAdmin())
}
