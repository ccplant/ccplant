package entities

import "slices"

const (
	PermissionGoogleList           Permission = "google_connection:list"
	PermissionGoogleCreate         Permission = "google_connection:create"
	PermissionGoogleRead           Permission = "google_connection:read"
	PermissionGoogleUpdate         Permission = "google_connection:update"
	PermissionGoogleDelete         Permission = "google_connection:delete"
	PermissionGoogleSecretSet      Permission = "google_connection_secret:set"
	PermissionGoogleSecretDelete   Permission = "google_connection_secret:delete"
	PermissionGoogleTest           Permission = "google_connection:test"
	PermissionGoogleListAvailable  Permission = "google_connection:list_available"
	PermissionGoogleIdentityList   Permission = "google_identity:list"
	PermissionGoogleIdentityLink   Permission = "google_identity:link"
	PermissionGoogleIdentityUnlink Permission = "google_identity:unlink"
)

var googleConnectionLegacyPermissions = map[Permission]Permission{
	PermissionGoogleList:           PermissionAdmin,
	PermissionGoogleCreate:         PermissionAdmin,
	PermissionGoogleRead:           PermissionAdmin,
	PermissionGoogleUpdate:         PermissionAdmin,
	PermissionGoogleDelete:         PermissionAdmin,
	PermissionGoogleSecretSet:      PermissionAdmin,
	PermissionGoogleSecretDelete:   PermissionAdmin,
	PermissionGoogleTest:           PermissionAdmin,
	PermissionGoogleListAvailable:  PermissionSessionRead,
	PermissionGoogleIdentityList:   PermissionSessionRead,
	PermissionGoogleIdentityLink:   PermissionSessionCreate,
	PermissionGoogleIdentityUnlink: PermissionSessionCreate,
}

// GoogleConnectionLegacyPermission returns the exact permission previously required by a route.
func GoogleConnectionLegacyPermission(operation Permission) Permission {
	return googleConnectionLegacyPermissions[operation]
}

// InheritLegacyGoogleConnectionPermissions upgrades permissions at credential
// restoration. The old router also allowed explicitly admin-scoped credentials
// to use admin routes, even when they had no admin role.
func InheritLegacyGoogleConnectionPermissions(permissions []Permission, adminRole bool) []Permission {
	// Older tokens could contain arbitrary permission strings. Only the
	// permissions that the old routes consulted can grant new operations.
	permissions = slices.DeleteFunc(slices.Clone(permissions), func(permission Permission) bool {
		return GoogleConnectionLegacyPermission(permission) != ""
	})
	return expandGoogleConnectionPermissions(permissions, adminRole)
}

func expandGoogleConnectionPermissions(permissions []Permission, adminRole bool) []Permission {
	result := slices.Clone(permissions)
	for operation, legacy := range googleConnectionLegacyPermissions {
		if (adminRole || slices.Contains(permissions, legacy)) && !slices.Contains(permissions, operation) {
			result = append(result, operation)
		}
	}
	slices.Sort(result[len(permissions):])
	return result
}

// GoogleConnectionPermissions resolves the permissions of an authenticated
// caller. Named tokens have an explicit, versioned permission set.
func (u *User) GoogleConnectionPermissions() []Permission {
	if !u.namedAPIToken {
		return expandGoogleConnectionPermissions(u.permissions, u.IsAdmin())
	}
	return u.Permissions()
}

// CanAdministerGoogleConnections preserves both administrator paths accepted by
// the former routes: an admin role or an explicit administrative capability.
func (u *User) CanAdministerGoogleConnections() bool {
	return u.IsAdmin() || slices.Contains(u.permissions, PermissionAdmin)
}
