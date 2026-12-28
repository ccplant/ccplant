package entities

import "slices"

const (
	PermissionWebhookCreate     Permission = "webhook:create"
	PermissionWebhookTeamCreate Permission = "webhook:create_team"
	PermissionWebhookList       Permission = "webhook:list"
	PermissionWebhookRead       Permission = "webhook:read"
	PermissionWebhookUpdate     Permission = "webhook:update"
	PermissionWebhookDelete     Permission = "webhook:delete"
	PermissionWebhookRotate     Permission = "webhook:rotate"
	PermissionWebhookTest       Permission = "webhook:test"
	PermissionWebhookExecute    Permission = "webhook:execute"
	PermissionWebhookTransfer   Permission = "webhook:transfer"
)

func WebhookPermissions() []Permission {
	return []Permission{PermissionWebhookCreate, PermissionWebhookTeamCreate, PermissionWebhookList, PermissionWebhookRead, PermissionWebhookUpdate, PermissionWebhookDelete, PermissionWebhookRotate, PermissionWebhookTest, PermissionWebhookExecute, PermissionWebhookTransfer}
}

// Management routes historically required authentication and ownership.
// Only team creation and ownership transfer also checked session:create.
func InheritLegacyWebhookPermissions(input []Permission) []Permission {
	ops := WebhookPermissions()
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) })
	if !slices.Contains(input, PermissionSessionCreate) && !slices.Contains(input, "*") {
		ops = slices.DeleteFunc(ops, func(p Permission) bool { return p == PermissionWebhookTeamCreate || p == PermissionWebhookTransfer })
	}
	return append(out, ops...)
}
