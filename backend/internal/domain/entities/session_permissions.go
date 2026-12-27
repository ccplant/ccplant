package entities

import "slices"

const (
	PermissionSessionStart          Permission = "session:start"
	PermissionSessionList           Permission = "session:search"
	PermissionSessionAnnotate       Permission = "session:annotate"
	PermissionSessionTerminate      Permission = "session:terminate"
	PermissionSessionPause          Permission = "session:pause"
	PermissionSessionResume         Permission = "session:resume"
	PermissionSessionRestart        Permission = "session:restart"
	PermissionSessionRestartStatus  Permission = "session:restart_status"
	PermissionSessionSuspend        Permission = "session:suspend"
	PermissionSessionStatus         Permission = "session:status"
	PermissionSessionStatusStream   Permission = "session:status_stream"
	PermissionSessionStatusWait     Permission = "session:status_wait"
	PermissionSessionMessages       Permission = "session:messages"
	PermissionSessionMessageWait    Permission = "session:message_wait"
	PermissionSessionSendMessage    Permission = "session:send_message"
	PermissionSessionEvents         Permission = "session:events"
	PermissionSessionControlEvents  Permission = "session:control_events"
	PermissionSessionRuntimeRead    Permission = "session:runtime_read"
	PermissionSessionRuntimeOperate Permission = "session:runtime_operate"
	PermissionSessionExport         Permission = "session:export"
	PermissionSessionACPInitialize  Permission = "session:acp_initialize"
	PermissionSessionACPNew         Permission = "session:acp_new"
	PermissionSessionACPList        Permission = "session:acp_list"
	PermissionSessionACPClose       Permission = "session:acp_close"
	PermissionSessionACPResume      Permission = "session:acp_resume"
	PermissionSessionACPLoad        Permission = "session:acp_load"
	PermissionSessionACPPrompt      Permission = "session:acp_prompt"
	PermissionSessionACPCancel      Permission = "session:acp_cancel"
	PermissionSessionACPConfig      Permission = "session:acp_config"
	PermissionSessionACPStop        Permission = "session:acp_stop"
	PermissionSessionACPEvents      Permission = "session:acp_events"
	PermissionSessionUsageRecord    Permission = "session:usage_record"
	PermissionSessionUsageRead      Permission = "session:usage_read"
	PermissionSessionUsageAggregate Permission = "session:usage_aggregate"
	PermissionSessionUsageDashboard Permission = "session:usage_dashboard"
	PermissionSessionUsageExport    Permission = "session:usage_export"
	PermissionSessionAdminUsage     Permission = "session:admin_usage"
	PermissionSessionAdminDashboard Permission = "session:admin_dashboard"
)

// Before v34 the owner-only endpoints had no permission gate. Keep their
// existing scope checks and restore only the operations the old router allowed.
var sessionOperations = []struct{ operation, legacy Permission }{
	{PermissionSessionStart, PermissionSessionCreate},
	{PermissionSessionList, ""},
	{PermissionSessionAnnotate, ""},
	{PermissionSessionTerminate, ""},
	{PermissionSessionPause, ""},
	{PermissionSessionResume, ""},
	{PermissionSessionRestart, ""},
	{PermissionSessionRestartStatus, ""},
	{PermissionSessionSuspend, ""},
	{PermissionSessionStatus, ""},
	{PermissionSessionStatusStream, ""},
	{PermissionSessionStatusWait, ""},
	{PermissionSessionMessages, ""},
	{PermissionSessionMessageWait, ""},
	{PermissionSessionSendMessage, ""},
	{PermissionSessionEvents, ""},
	{PermissionSessionControlEvents, PermissionSessionRead},
	{PermissionSessionRuntimeRead, ""},
	{PermissionSessionRuntimeOperate, ""},
	{PermissionSessionExport, ""},
	{PermissionSessionACPInitialize, PermissionSessionRead},
	{PermissionSessionACPNew, PermissionSessionRead},
	{PermissionSessionACPList, PermissionSessionRead},
	{PermissionSessionACPClose, PermissionSessionRead},
	{PermissionSessionACPResume, PermissionSessionRead},
	{PermissionSessionACPLoad, PermissionSessionRead},
	{PermissionSessionACPPrompt, PermissionSessionRead},
	{PermissionSessionACPCancel, PermissionSessionRead},
	{PermissionSessionACPConfig, PermissionSessionRead},
	{PermissionSessionACPStop, PermissionSessionRead},
	{PermissionSessionACPEvents, PermissionSessionRead},
	{PermissionSessionUsageRecord, PermissionSessionRead},
	{PermissionSessionUsageRead, PermissionSessionRead},
	{PermissionSessionUsageAggregate, PermissionSessionRead},
	{PermissionSessionUsageDashboard, PermissionSessionRead},
	{PermissionSessionUsageExport, PermissionSessionRead},
	{PermissionSessionAdminUsage, PermissionAdmin},
	{PermissionSessionAdminDashboard, PermissionAdmin},
}

func SessionPermissions() []Permission {
	result := make([]Permission, 0, len(sessionOperations))
	for _, item := range sessionOperations {
		result = append(result, item.operation)
	}
	return result
}
func IsSessionOperation(p Permission) bool {
	for _, item := range sessionOperations {
		if item.operation == p {
			return true
		}
	}
	return false
}
func InheritLegacySessionPermissions(input []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), IsSessionOperation)
	for _, item := range sessionOperations {
		if admin || item.legacy == "" || slices.Contains(input, item.legacy) {
			out = append(out, item.operation)
		}
	}
	return out
}

func (u *User) refreshSessionDefaults() {
	u.sessionDefaults = nil
	if !u.namedAPIToken {
		u.sessionDefaults = InheritLegacySessionPermissions(u.permissions, false)
	}
}
