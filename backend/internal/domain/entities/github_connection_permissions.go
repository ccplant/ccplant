package entities

import "slices"

const (
	PermissionGitHubUse             Permission = "github_connection:use"
	PermissionGitHubList            Permission = "github_connection:list"
	PermissionGitHubCreate          Permission = "github_connection:create"
	PermissionGitHubRead            Permission = "github_connection:read"
	PermissionGitHubUpdate          Permission = "github_connection:update"
	PermissionGitHubDelete          Permission = "github_connection:delete"
	PermissionGitHubSecretSet       Permission = "github_connection_secret:set"
	PermissionGitHubSecretDelete    Permission = "github_connection_secret:delete"
	PermissionGitHubTest            Permission = "github_connection:test"
	PermissionGitHubAppKeySet       Permission = "github_app_private_key:set"
	PermissionGitHubAppKeyDelete    Permission = "github_app_private_key:delete"
	PermissionGitHubAppTest         Permission = "github_app:test"
	PermissionGitHubPrincipalDelete Permission = "github_principal:delete"
	PermissionGitHubPrincipalRepair Permission = "github_principal:repair"
	PermissionGitHubListAvailable   Permission = "github_connection:list_available"
	PermissionGitHubIdentityList    Permission = "github_identity:list"
	PermissionGitHubIdentityLink    Permission = "github_identity:link"
	PermissionGitHubIdentityUnlink  Permission = "github_identity:unlink"
)

var githubConnectionLegacyPermissions = map[Permission]Permission{
	PermissionGitHubUse:             PermissionSessionCreate,
	PermissionGitHubList:            PermissionAdmin,
	PermissionGitHubCreate:          PermissionAdmin,
	PermissionGitHubRead:            PermissionAdmin,
	PermissionGitHubUpdate:          PermissionAdmin,
	PermissionGitHubDelete:          PermissionAdmin,
	PermissionGitHubSecretSet:       PermissionAdmin,
	PermissionGitHubSecretDelete:    PermissionAdmin,
	PermissionGitHubTest:            PermissionAdmin,
	PermissionGitHubAppKeySet:       PermissionAdmin,
	PermissionGitHubAppKeyDelete:    PermissionAdmin,
	PermissionGitHubAppTest:         PermissionAdmin,
	PermissionGitHubPrincipalDelete: PermissionAdmin,
	PermissionGitHubPrincipalRepair: PermissionAdmin,
	PermissionGitHubListAvailable:   PermissionSessionRead,
	PermissionGitHubIdentityList:    PermissionSessionRead,
	PermissionGitHubIdentityLink:    PermissionSessionCreate,
	PermissionGitHubIdentityUnlink:  PermissionSessionCreate,
}

// GitHubConnectionLegacyPermission returns the exact permission previously required by a route.
func GitHubConnectionLegacyPermission(operation Permission) Permission {
	return githubConnectionLegacyPermissions[operation]
}

// InheritLegacyGitHubConnectionPermissions upgrades permissions at credential
// restoration. The old router also allowed explicitly admin-scoped credentials
// to use admin routes, even when they had no admin role.
func InheritLegacyGitHubConnectionPermissions(permissions []Permission, adminRole bool) []Permission {
	// Older tokens could contain arbitrary permission strings. Only the
	// permissions that the old routes consulted can grant new operations.
	permissions = slices.DeleteFunc(slices.Clone(permissions), func(permission Permission) bool {
		return GitHubConnectionLegacyPermission(permission) != ""
	})
	return expandGitHubConnectionPermissions(permissions, adminRole)
}

func expandGitHubConnectionPermissions(permissions []Permission, adminRole bool) []Permission {
	result := slices.Clone(permissions)
	for operation, legacy := range githubConnectionLegacyPermissions {
		if (adminRole || slices.Contains(permissions, legacy)) && !slices.Contains(permissions, operation) {
			result = append(result, operation)
		}
	}
	slices.Sort(result[len(permissions):])
	return result
}

// GitHubConnectionPermissions resolves the permissions of an authenticated
// caller. Named tokens have an explicit, versioned permission set.
func (u *User) GitHubConnectionPermissions() []Permission {
	if !u.namedAPIToken {
		return slices.Clone(u.githubDefaults)
	}
	return u.Permissions()
}

// CanAdministerGitHubConnections preserves both administrator paths accepted by
// the former routes: an admin role or an explicit administrative capability.
func (u *User) CanAdministerGitHubConnections() bool {
	return u.IsAdmin() || slices.Contains(u.permissions, PermissionAdmin)
}

func (u *User) refreshGitHubDefaults() {
	if !u.namedAPIToken {
		u.githubDefaults = expandGitHubConnectionPermissions(u.permissions, u.IsAdmin())
	}
}

// v4 already introduced the management and identity operations. Only use
// was previously implicit; do not re-expand the other operations.
func InheritLegacyGitHubUse(ps []Permission) []Permission {
	result := slices.Clone(ps)
	result = slices.DeleteFunc(result, func(p Permission) bool { return p == PermissionGitHubUse })
	if slices.Contains(result, PermissionSessionCreate) {
		result = append(result, PermissionGitHubUse)
	}
	return result
}
