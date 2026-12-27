package entities

import "slices"

const (
	PermissionSlackPostingConfigure Permission = "slack_posting:configure"
	PermissionProfileSecretDetach   Permission = "session_profile:secret_detach"
	PermissionProfileRead           Permission = "session_profile:read"
	PermissionProfileCreate         Permission = "session_profile:create"
	PermissionProfileUpdate         Permission = "session_profile:update"
	PermissionProfileDelete         Permission = "session_profile:delete"
	PermissionProfileRollback       Permission = "session_profile:rollback"
	PermissionProfileCopy           Permission = "session_profile:copy"
	PermissionProfileTransfer       Permission = "session_profile:transfer"
)

func ProfilePermissions() []Permission {
	return []Permission{
		PermissionProfileRead, PermissionProfileCreate, PermissionProfileUpdate,
		PermissionProfileDelete, PermissionProfileRollback, PermissionProfileCopy, PermissionProfileTransfer, PermissionProfileSecretDetach,
	}
}

// InheritLegacyProfilePermissions preserves the profile operations formerly
// authorized by session permissions. New token records use explicit permissions.
func InheritLegacyProfilePermissions(permissions []Permission) []Permission {
	result := slices.Clone(permissions)
	for _, permission := range ProfilePermissions() {
		legacy := legacyProfilePermission(permission)
		if legacy != "" && slices.Contains(permissions, legacy) && !slices.Contains(result, permission) {
			result = append(result, permission)
		}
	}
	return result
}

func legacyProfilePermission(permission Permission) Permission {
	switch permission {
	case PermissionProfileRead:
		return PermissionSessionRead
	case PermissionProfileCreate, PermissionProfileUpdate, PermissionProfileDelete,
		PermissionProfileRollback, PermissionProfileCopy, PermissionProfileSecretDetach:
		return PermissionSessionCreate
	default:
		return ""
	}
}

// MarkNamedAPIToken makes the authenticated user's permissions explicit.
func (u *User) MarkNamedAPIToken() {
	u.namedAPIToken = true
	u.githubDefaults = nil
	u.shareDefaults = nil
	u.oneTimeDefaults = nil
	u.runnerDefaults = nil
	u.notificationDefaults = nil
	u.membershipDefaults = nil
	u.poolDefaults = nil
	u.codexDefaults = nil
	u.antigravityDefaults = nil
	u.storageDefaults = nil
	u.settingsDefaults = nil
	u.userFileDefaults = nil
	u.profileDefaults = nil
}

// Keep role defaults separate from explicit permissions. Authentication may
// mark a user as a named token after constructing it from the local account.
func (u *User) refreshProfileDefaults() {
	if !u.namedAPIToken {
		expanded := InheritPostingConfiguration(InheritLegacyProfilePermissions(u.permissions))
		u.profileDefaults = expanded[len(u.permissions):]
	}
}

// InheritPostingConfiguration runs after the legacy profile operations have been expanded.
func InheritPostingConfiguration(perms []Permission) []Permission {
	for _, op := range []Permission{PermissionProfileCreate, PermissionProfileUpdate, PermissionProfileRollback} {
		if slices.Contains(perms, op) && !slices.Contains(perms, PermissionSlackPostingConfigure) {
			return append(slices.Clone(perms), PermissionSlackPostingConfigure)
		}
	}
	return perms
}
