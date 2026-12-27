package entities

import "slices"

const (
	PermissionSlackBotCreate     Permission = "slackbot:create"
	PermissionSlackBotList       Permission = "slackbot:list"
	PermissionSlackBotRead       Permission = "slackbot:read"
	PermissionSlackBotUpdate     Permission = "slackbot:update"
	PermissionSlackBotDelete     Permission = "slackbot:delete"
	PermissionSlackBotSimulate   Permission = "slackbot:simulate"
	PermissionSlackBotExecute    Permission = "slackbot:execute"
	PermissionSlackBotTransfer   Permission = "slackbot:transfer"
	PermissionSlackBotConnection Permission = "slackbot:connection"
	PermissionSlackBotIdentities Permission = "slackbot:identities"
)

func SlackBotPermissions() []Permission {
	return []Permission{PermissionSlackBotCreate, PermissionSlackBotList, PermissionSlackBotRead, PermissionSlackBotUpdate, PermissionSlackBotDelete, PermissionSlackBotSimulate, PermissionSlackBotExecute, PermissionSlackBotTransfer, PermissionSlackBotConnection, PermissionSlackBotIdentities}
}

// The management routes checked ownership, while transfer also required session:create.
func InheritLegacySlackBotPermissions(input []Permission) []Permission {
	ops := SlackBotPermissions()
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) })
	for _, p := range ops {
		if p != PermissionSlackBotTransfer || slices.Contains(input, PermissionSessionCreate) || slices.Contains(input, "*") {
			out = append(out, p)
		}
	}
	return out
}
