package entities

const APITokenRoleSessionTaskRunner = "session-task-runner"

// APITokenRolePermissions defines the permissions granted by each built-in
// issuance role. Only the expanded permissions are stored on the token.
func APITokenRolePermissions(role string) []Permission {
	switch role {
	case "session-viewer":
		return []Permission{
			PermissionSessionRead, PermissionSessionList,
			PermissionSessionStatus, PermissionSessionStatusStream, PermissionSessionStatusWait,
			PermissionSessionMessages, PermissionSessionMessageWait, PermissionSessionEvents,
		}
	case APITokenRoleSessionTaskRunner:
		return append(APITokenRolePermissions("session-viewer"),
			PermissionSessionSendMessage, PermissionSessionACPInitialize, PermissionSessionACPList,
			PermissionSessionACPLoad, PermissionSessionACPPrompt, PermissionSessionACPCancel, PermissionSessionACPEvents,
		)
	case "session-operator":
		return append(APITokenRolePermissions("session-viewer"),
			PermissionSessionCreate, PermissionSessionStart, PermissionSessionSendMessage,
			PermissionSessionPause, PermissionSessionResume, PermissionSessionSuspend,
			PermissionSessionRestart, PermissionSessionRestartStatus, PermissionSessionTerminate,
		)
	case "storage-viewer":
		return []Permission{PermissionStorageList, PermissionStorageRead, PermissionStorageFileList, PermissionStorageFileRead}
	case "storage-manager":
		return StoragePermissions()
	case "workspace-viewer":
		return []Permission{PermissionWorkspaceList, PermissionWorkspaceRead}
	case "workspace-manager":
		return WorkspacePermissions()
	default:
		return nil
	}
}
