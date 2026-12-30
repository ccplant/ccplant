package entities

import (
	"slices"
	"strings"
)

const (
	PermissionAPITokenIssue  Permission = "api_token:issue"
	PermissionAPITokenList   Permission = "api_token:list"
	PermissionAPITokenRead   Permission = "api_token:read"
	PermissionAPITokenRevoke Permission = "api_token:revoke"
)

func APITokenPermissions() []Permission {
	return []Permission{PermissionAPITokenIssue, PermissionAPITokenList, PermissionAPITokenRead, PermissionAPITokenRevoke}
}

// DELETE historically required session:read, including for team creators.
func InheritLegacyAPITokenPermissions(perms []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(perms), func(p Permission) bool { return slices.Contains(APITokenPermissions(), p) })
	if admin {
		return append(out, APITokenPermissions()...)
	}
	if slices.Contains(perms, PermissionSessionCreate) {
		out = append(out, PermissionAPITokenIssue)
	}
	if slices.Contains(perms, PermissionSessionRead) {
		out = append(out, PermissionAPITokenList, PermissionAPITokenRead, PermissionAPITokenRevoke)
	}
	return out
}

// TokenDelegationCheck snapshots permission inputs before handlers can change
// the Echo user. A named administrator can only delegate explicit permissions.
func (u *User) TokenDelegationCheck() func(Permission) bool {
	frozen := *u
	frozen.roles = slices.Clone(u.roles)
	frozen.permissions = slices.Clone(u.permissions)
	frozen.profileDefaults = slices.Clone(u.profileDefaults)
	frozen.storageDefaults = slices.Clone(u.storageDefaults)
	frozen.settingsDefaults = slices.Clone(u.settingsDefaults)
	frozen.userFileDefaults = slices.Clone(u.userFileDefaults)
	frozen.shareDefaults = slices.Clone(u.shareDefaults)
	frozen.codexDefaults = slices.Clone(u.codexDefaults)
	frozen.oneTimeDefaults = slices.Clone(u.oneTimeDefaults)
	frozen.runnerDefaults = slices.Clone(u.runnerDefaults)
	frozen.notificationDefaults = slices.Clone(u.notificationDefaults)
	frozen.poolDefaults = slices.Clone(u.poolDefaults)
	frozen.membershipDefaults = slices.Clone(u.membershipDefaults)
	return func(p Permission) bool {
		if p == "" || p == "*" || IsRetiredTokenPermission(p) || p == PermissionAdmin && !frozen.IsAdmin() {
			return false
		}
		return (!frozen.namedAPIToken || slices.Contains(frozen.permissions, p)) && frozen.HasPermission(p)
	}
}

// SessionBrokerPermissions describes the default operations available through the broker.
func SessionBrokerPermissions() []Permission {
	return MigratedTokenPermissions([]Permission{PermissionSessionCreate, PermissionSessionRead, PermissionSessionUpdate, PermissionSessionDelete})
}

// MigratedTokenPermissions expands the permissions implicit in legacy credentials.
func MigratedTokenPermissions(perms []Permission) []Permission {
	perms = InheritLegacySessionPoolPermissions(perms, false)
	perms = InheritLegacyAPITokenPermissions(perms, false)
	perms = StripLegacyLocalUserPermissions(perms)
	perms = InheritLegacySystemSettingsPermissions(perms)
	perms = InheritLegacySharePermissions(perms)
	perms = InheritLegacyTeamPermissions(perms, false)
	perms = InheritLegacyMembershipPermissions(perms, false)
	perms = InheritLegacyRunnerPermissions(perms, false)
	perms = InheritLegacyStoragePermissions(perms)
	perms = InheritLegacyProfilePermissions(perms)
	perms = InheritLegacyWorkspacePermissions(perms)
	perms = InheritLegacyGoogleConnectionPermissions(perms, false)
	perms = InheritLegacyGitHubConnectionPermissions(perms, false)
	perms = InheritLegacySandboxDomainPermissions(perms, false)
	perms = InheritLegacySessionSecretPermissions(perms, false)
	perms = InheritLegacyCredentialPermissions(perms, false)
	perms = InheritLegacySettingsSecretPermissions(perms, false)
	perms = InheritLegacySettingsPermissions(perms, false)
	perms = InheritLegacyUserFilePermissions(perms, false)
	perms = InheritLegacySandboxPolicyPermissions(perms, false)
	perms = InheritLegacySlackIdentityPermissions(perms, false)
	perms = InheritLegacyAuditPermissions(perms)
	perms = InheritLegacySessionPermissions(perms, false)
	perms = InheritLegacyWebhookPermissions(perms)
	perms = InheritLegacySlackBotPermissions(perms)
	perms = InheritPostingConfiguration(perms)
	perms = InheritLegacySchedulePermissions(perms)
	perms = InheritLegacyNotificationPermissions(perms, false)
	perms = InheritLegacySessionManagerPermissions(perms, false)
	perms = InheritLegacyAddonPermissions(perms, false)
	return InheritLegacyAntigravityPermissions(InheritLegacyCodexPermissions(InheritLegacyOneTimeSecretPermissions(perms)))
}

// IsRetiredTokenPermission keeps obsolete grants out of both new tokens and
// metadata restored from older versions.
func IsRetiredTokenPermission(p Permission) bool {
	return strings.HasPrefix(string(p), "personal_api_key:")
}
