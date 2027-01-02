package auth

import "github.com/takutakahashi/agentapi-proxy/internal/domain/entities"

// triggerExecutorPermissions defines the internal trigger-executor role for
// verified schedule, webhook and Slack bot executions on POST /start.
// Keep it outside the API token role catalog. The signed claims determine
// the actor and team scope independently of these operations.
func triggerExecutorPermissions() []entities.Permission {
	return []entities.Permission{
		entities.PermissionSessionStart,
		entities.PermissionSessionCreate,
		entities.PermissionSessionRead,
		entities.PermissionSessionPoolUse,
		entities.PermissionWorkspaceUse,
		entities.PermissionCredentialsUse,
		entities.PermissionSandboxPolicyAssign,
		entities.PermissionStorageAttach,
		entities.PermissionUserFileUse,
	}
}
