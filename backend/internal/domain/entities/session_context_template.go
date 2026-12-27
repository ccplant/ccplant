package entities

import "time"

const (
	SessionContextTemplatePreparing = "preparing"
	SessionContextTemplateReady     = "ready"
)

// SessionContextTemplate is an immutable checkpoint converted from a session.
type SessionContextTemplate struct {
	StorageUID       string            `json:"-"`
	ResourceVersion  string            `json:"-"`
	AllowPersonalUse bool              `json:"allow_personal_use,omitempty"`
	ID               string            `json:"id"`
	SourceSessionID  string            `json:"source_session_id"`
	SnapshotID       string            `json:"snapshot_id"`
	Name             string            `json:"name"`
	Description      string            `json:"description,omitempty"`
	OwnerUserID      string            `json:"owner_user_id"`
	Scope            ResourceScope     `json:"scope"`
	TeamID           string            `json:"team_id,omitempty"`
	AgentType        string            `json:"agent_type"`
	SessionProfileID string            `json:"session_profile_id,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	Status           string            `json:"status"`
	CreatedAt        time.Time         `json:"created_at"`
	LastUsedAt       *time.Time        `json:"last_used_at,omitempty"`
	UseCount         int64             `json:"use_count"`
}

// AllowsPersonalRestore checks the workspace's opt-in for a personal destination.
func (t *SessionContextTemplate) AllowsPersonalRestore(scope ResourceScope, teamID string) bool {
	return t.Scope == ScopeTeam && t.TeamID != "" && t.AllowPersonalUse && scope == ScopeUser && teamID == ""
}

// WorkspaceSelector identifies a reusable workspace at session start time.
// Name and Tags are deliberately resolved on every start so replacing a
// workspace does not require updating the trigger that refers to it.
type WorkspaceSelector struct {
	ID   string            `json:"id,omitempty"`
	Name string            `json:"name,omitempty"`
	Tags map[string]string `json:"tags,omitempty"`
}
