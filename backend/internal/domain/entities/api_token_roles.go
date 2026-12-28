package entities

const APITokenRoleSessionTaskRunner = "session-task-runner"

type APITokenRoleDefinition struct {
	ID            string       `json:"id"`
	Resource      string       `json:"resource"`
	ResourceLabel string       `json:"resource_label"`
	Label         string       `json:"label"`
	Permissions   []Permission `json:"permissions"`
}

type apiTokenResourceRoles struct {
	id, label      string
	viewer, editor []Permission
}

// Viewer permissions and additional editor permissions are explicit so a new
// resource operation is granted by an existing role only after review.
var apiTokenResourceRoleCatalog = []apiTokenResourceRoles{
	{
		id: "session", label: "セッション",
		viewer: sessionViewerPermissions(),
		editor: []Permission{
			PermissionSessionCreate, PermissionSessionStart, PermissionSessionUpdate,
			PermissionSessionDelete, PermissionSessionAnnotate, PermissionSessionTerminate,
			PermissionSessionPause, PermissionSessionResume, PermissionSessionRestart,
			PermissionSessionSuspend, PermissionSessionSendMessage, PermissionSessionACPNew,
			PermissionSessionACPResume, PermissionSessionACPPrompt, PermissionSessionACPCancel,
			PermissionSessionACPClose, PermissionSessionACPStop, PermissionSessionRestartStatus,
			PermissionSessionACPInitialize, PermissionSessionACPList, PermissionSessionACPLoad,
			PermissionSessionACPEvents, PermissionSessionUsageRead, PermissionSessionUsageAggregate, PermissionSessionUsageDashboard,
		},
	},
	{
		id: "session-profile", label: "Session Profile",
		viewer: []Permission{
			PermissionProfileRead,
		},
		editor: []Permission{
			PermissionProfileCreate, PermissionProfileUpdate, PermissionProfileDelete,
			PermissionProfileRollback, PermissionProfileCopy,
		},
	},
	{
		id: "session-secret", label: "セッション内 Secret",
		viewer: []Permission{
			PermissionSessionSecretList,
		},
		editor: []Permission{
			PermissionSessionSecretCreate,
		},
	},
	{
		id: "session-share", label: "セッション共有",
		viewer: []Permission{
			PermissionShareRead, PermissionShareView,
		},
		editor: []Permission{
			PermissionShareCreate, PermissionShareUpdate, PermissionShareRevoke,
			PermissionSharePrompt,
		},
	},
	{
		id: "storage", label: "ストレージ",
		viewer: []Permission{
			PermissionStorageList, PermissionStorageRead, PermissionStorageFileList,
			PermissionStorageFileRead,
		},
		editor: []Permission{
			PermissionStorageCreate, PermissionStorageUpdate, PermissionStorageDelete,
			PermissionStorageFilePut, PermissionStorageFileDelete, PermissionStorageAttach,
		},
	},
	{
		id: "workspace", label: "Workspace",
		viewer: []Permission{
			PermissionWorkspaceList, PermissionWorkspaceRead,
		},
		editor: []Permission{
			PermissionWorkspaceCreate, PermissionWorkspaceImport, PermissionWorkspaceUpdate,
			PermissionWorkspaceDelete, PermissionWorkspaceUse,
		},
	},
	{
		id: "user-file", label: "ユーザーファイル",
		viewer: []Permission{
			PermissionUserFileList, PermissionUserFileRead,
		},
		editor: []Permission{
			PermissionUserFileCreate, PermissionUserFileUpdate, PermissionUserFileDelete,
			PermissionUserFileUse,
		},
	},
	{
		id: "settings", label: "設定",
		viewer: []Permission{
			PermissionSettingsList, PermissionSettingsRead,
		},
		editor: []Permission{
			PermissionSettingsWrite, PermissionSettingsDelete,
		},
	},
	{
		id: "settings-secret", label: "Settings Secret",
		viewer: []Permission{
			PermissionSettingsSecretList,
		},
		editor: []Permission{
			PermissionSettingsSecretCreate, PermissionSettingsSecretUpdate, PermissionSettingsSecretValues,
			PermissionSettingsSecretDelete, PermissionSettingsSecretUse,
		},
	},
	{
		id: "system-settings", label: "システム設定",
		viewer: []Permission{
			PermissionSystemSettingsRead, PermissionSystemSettingsList,
		},
		editor: []Permission{
			PermissionSystemSettingsUpdate,
		},
	},
	{
		id: "memory", label: "Memory",
		viewer: []Permission{
			PermissionMemorySearch, PermissionMemoryRead,
		},
		editor: []Permission{
			PermissionMemorySave, PermissionMemoryUpdate, PermissionMemoryDelete,
		},
	},
	{
		id: "team", label: "チーム",
		viewer: []Permission{
			PermissionTeamList, PermissionTeamRead,
		},
		editor: []Permission{
			PermissionTeamCreate, PermissionTeamRename, PermissionTeamDelete,
		},
	},
	{
		id: "team-membership", label: "チームメンバー",
		viewer: []Permission{
			PermissionMembershipRead,
		},
		editor: []Permission{
			PermissionMembershipSync, PermissionMembershipGrant, PermissionMembershipRevoke,
			PermissionMembershipRole,
		},
	},
	{
		id: "api-token", label: "API トークン",
		viewer: []Permission{
			PermissionAPITokenList, PermissionAPITokenRead,
		},
		editor: []Permission{
			PermissionAPITokenIssue, PermissionAPITokenRevoke,
		},
	},
	{
		id: "personal-api-key", label: "個人 API キー",
		viewer: []Permission{
			PermissionPersonalAPIKeyRead,
		},
		editor: []Permission{
			PermissionPersonalAPIKeyRevoke,
		},
	},
	{
		id: "local-user", label: "ローカルユーザー",
		viewer: []Permission{
			PermissionLocalUserList, PermissionLocalUserRead, PermissionLocalUserTokenList,
		},
		editor: []Permission{
			PermissionLocalUserCreate, PermissionLocalUserUpdate, PermissionLocalUserDelete,
			PermissionLocalUserSuspend, PermissionLocalUserResume, PermissionLocalUserDeactivate,
		},
	},
	{
		id: "session-pool", label: "Session Pool",
		viewer: []Permission{
			PermissionSessionPoolList, PermissionSessionPoolAvailable, PermissionSessionPoolCapacity,
			PermissionSessionPoolSupplierList, PermissionSessionPoolBindingList,
		},
		editor: []Permission{
			PermissionSessionPoolUse, PermissionSessionPoolCreate, PermissionSessionPoolUpdate,
			PermissionSessionPoolDelete, PermissionSessionPoolSupplierCreate, PermissionSessionPoolSupplierUpdate,
			PermissionSessionPoolSupplierDelete, PermissionSessionPoolBindingCreate, PermissionSessionPoolBindingUpdate,
			PermissionSessionPoolBindingDelete,
		},
	},
	{
		id: "session-manager", label: "Session Manager",
		viewer: []Permission{
			PermissionSessionManagerAvailable, PermissionSessionManagerList, PermissionSessionManagerRead,
			PermissionSessionManagerLogs,
		},
		editor: []Permission{
			PermissionSessionManagerRegister, PermissionSessionManagerUpdate, PermissionSessionManagerDelete,
			PermissionSessionManagerRestart, PermissionSessionManagerUpgrade,
		},
	},
	{
		id: "session-runner", label: "Session Runner",
		viewer: []Permission{
			PermissionRunnerList, PermissionRunnerLogs,
		},
		editor: []Permission{
			PermissionRunnerDelete,
		},
	},
	{
		id: "audit-event", label: "監査イベント",
		viewer: []Permission{
			PermissionAuditList, PermissionAuditRead, PermissionAuditExecutorList,
			PermissionAuditExecutorRead, PermissionAuditRetentionRead,
		},
		editor: []Permission{
			PermissionAuditRetentionUpdate,
		},
	},
	{
		id: "addon", label: "Addon",
		viewer: []Permission{
			PermissionAddonCatalogList,
		},
		editor: []Permission{
			PermissionAddonExecute,
		},
	},
	{
		id: "team-addon", label: "チーム Addon",
		viewer: []Permission{
			PermissionTeamAddonList,
		},
		editor: []Permission{
			PermissionTeamAddonCreate, PermissionTeamAddonDiscover, PermissionTeamAddonUpdate,
			PermissionTeamAddonDelete,
		},
	},
	{
		id: "system-addon", label: "システム Addon",
		viewer: []Permission{
			PermissionSystemAddonList,
		},
		editor: []Permission{
			PermissionSystemAddonCreate, PermissionSystemAddonDiscover, PermissionSystemAddonUpdate,
			PermissionSystemAddonDelete,
		},
	},
	{
		id: "schedule", label: "スケジュール",
		viewer: []Permission{
			PermissionScheduleList, PermissionScheduleRead, PermissionScheduleHistory,
		},
		editor: []Permission{
			PermissionScheduleCreate, PermissionScheduleTeamCreate, PermissionScheduleUpdate,
			PermissionScheduleDelete, PermissionScheduleTrigger,
		},
	},
	{
		id: "webhook", label: "Webhook",
		viewer: []Permission{
			PermissionWebhookList, PermissionWebhookRead,
		},
		editor: []Permission{
			PermissionWebhookCreate, PermissionWebhookTeamCreate, PermissionWebhookUpdate,
			PermissionWebhookDelete, PermissionWebhookTest, PermissionWebhookExecute,
		},
	},
	{
		id: "slackbot", label: "SlackBot",
		viewer: []Permission{
			PermissionSlackBotList, PermissionSlackBotRead,
		},
		editor: []Permission{
			PermissionSlackBotCreate, PermissionSlackBotUpdate, PermissionSlackBotDelete,
			PermissionSlackBotSimulate, PermissionSlackBotExecute,
		},
	},
	{
		id: "slack-identity", label: "Slack Identity",
		viewer: []Permission{PermissionSlackIdentityRead},
		editor: []Permission{PermissionSlackIdentityLink, PermissionSlackIdentityUnlink},
	},
	{
		id: "notification", label: "通知",
		viewer: []Permission{
			PermissionNotificationListSubscriptions, PermissionNotificationHistory,
		},
		editor: []Permission{
			PermissionNotificationSubscribe, PermissionNotificationUnsubscribe, PermissionNotificationSend,
			PermissionNotificationConfigure, PermissionNotificationMarkRead,
		},
	},
	{
		id: "google-connection", label: "Google 接続",
		viewer: []Permission{
			PermissionGoogleList, PermissionGoogleRead, PermissionGoogleListAvailable,
		},
		editor: []Permission{
			PermissionGoogleCreate, PermissionGoogleUpdate, PermissionGoogleDelete,
			PermissionGoogleTest,
		},
	},
	{
		id: "github-connection", label: "GitHub 接続",
		viewer: []Permission{
			PermissionGitHubList, PermissionGitHubRead, PermissionGitHubListAvailable,
		},
		editor: []Permission{
			PermissionGitHubCreate, PermissionGitHubUpdate, PermissionGitHubDelete,
			PermissionGitHubTest, PermissionGitHubUse,
		},
	},
	{
		id: "google-identity", label: "Google Identity",
		viewer: []Permission{
			PermissionGoogleIdentityList,
		},
		editor: []Permission{
			PermissionGoogleIdentityLink, PermissionGoogleIdentityUnlink,
		},
	},
	{
		id: "github-identity", label: "GitHub Identity",
		viewer: []Permission{
			PermissionGitHubIdentityList,
		},
		editor: []Permission{
			PermissionGitHubIdentityLink, PermissionGitHubIdentityUnlink,
		},
	},
	{
		id: "credentials", label: "資格情報",
		viewer: []Permission{
			PermissionCredentialsList, PermissionCredentialsRead,
		},
		editor: []Permission{
			PermissionCredentialsWrite, PermissionCredentialsDelete, PermissionCredentialsUse,
		},
	},
	{
		id: "codex-auth", label: "Codex 認証",
		viewer: []Permission{
			PermissionCodexConfig, PermissionCodexRead,
		},
		editor: []Permission{
			PermissionCodexCreate, PermissionCodexCancel, PermissionCodexExchange,
		},
	},
	{
		id: "antigravity-auth", label: "Antigravity 認証",
		viewer: []Permission{
			PermissionAntigravityConfig, PermissionAntigravityRead,
		},
		editor: []Permission{
			PermissionAntigravityCreate, PermissionAntigravityCancel, PermissionAntigravityInput,
		},
	},
	{
		id: "sandbox-policy", label: "Sandbox Policy",
		viewer: []Permission{
			PermissionSandboxPolicyList, PermissionSandboxPolicyRead,
		},
		editor: []Permission{
			PermissionSandboxPolicyCreate, PermissionSandboxPolicyUpdate, PermissionSandboxPolicyDelete,
			PermissionSandboxPolicyAssign,
		},
	},
	{
		id: "sandbox-domain", label: "Sandbox Domain",
		viewer: []Permission{
			PermissionSandboxDomainReadSession, PermissionSandboxDomainReadPolicy,
		},
		editor: []Permission{
			PermissionSandboxDomainReplaceIgnored,
		},
	},
}

// APITokenRoleDefinitions lists the roles shown when issuing a token.
func APITokenRoleDefinitions() []APITokenRoleDefinition {
	roles := []APITokenRoleDefinition{{
		ID: APITokenRoleSessionTaskRunner, Resource: "session", ResourceLabel: "セッション", Label: "既存セッションでタスクを実行",
		Permissions: APITokenRolePermissions(APITokenRoleSessionTaskRunner),
	}}
	for _, resource := range apiTokenResourceRoleCatalog {
		roles = append(roles, APITokenRoleDefinition{
			ID: resource.id + "-viewer", Resource: resource.id, ResourceLabel: resource.label, Label: resource.label + " 閲覧",
			Permissions: copyPermissions(resource.viewer),
		}, APITokenRoleDefinition{
			ID: resource.id + "-editor", Resource: resource.id, ResourceLabel: resource.label, Label: resource.label + " 編集",
			Permissions: append(copyPermissions(resource.viewer), resource.editor...),
		})
	}
	return roles
}

// APITokenRolePermissions expands built-in role IDs at issuance.
func APITokenRolePermissions(role string) []Permission {
	switch role {
	case APITokenRoleSessionTaskRunner:
		return append(sessionViewerPermissions(),
			PermissionSessionSendMessage, PermissionSessionACPInitialize, PermissionSessionACPList,
			PermissionSessionACPLoad, PermissionSessionACPPrompt, PermissionSessionACPCancel, PermissionSessionACPEvents,
		)
	case "session-operator":
		return append(sessionViewerPermissions(),
			PermissionSessionCreate, PermissionSessionStart, PermissionSessionSendMessage,
			PermissionSessionPause, PermissionSessionResume, PermissionSessionSuspend,
			PermissionSessionRestart, PermissionSessionRestartStatus, PermissionSessionTerminate,
		)
	case "storage-manager":
		return StoragePermissions()
	case "workspace-manager":
		return WorkspacePermissions()
	}
	for _, resource := range apiTokenResourceRoleCatalog {
		switch role {
		case resource.id + "-viewer":
			return copyPermissions(resource.viewer)
		case resource.id + "-editor":
			return append(copyPermissions(resource.viewer), resource.editor...)
		}
	}
	return nil
}

func sessionViewerPermissions() []Permission {
	return []Permission{
		PermissionSessionRead, PermissionSessionList,
		PermissionSessionStatus, PermissionSessionStatusStream, PermissionSessionStatusWait,
		PermissionSessionMessages, PermissionSessionMessageWait, PermissionSessionEvents,
	}
}
