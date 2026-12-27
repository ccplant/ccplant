package entities

import (
	"slices"
	"time"
)

const (
	PermissionMemorySave   Permission = "memory:save"
	PermissionMemorySearch Permission = "memory:search"
	PermissionMemoryRead   Permission = "memory:read"
	PermissionMemoryUpdate Permission = "memory:update"
	PermissionMemoryDelete Permission = "memory:delete"
)

func MemoryPermissions() []Permission {
	return []Permission{PermissionMemorySave, PermissionMemorySearch, PermissionMemoryRead, PermissionMemoryUpdate, PermissionMemoryDelete}
}

// Memory had no active routes when v22 tokens were issued. Values with
// these spellings were unknown and must not become grants on restoration.
func StripLegacyMemoryPermissions(ps []Permission) []Permission {
	return slices.DeleteFunc(slices.Clone(ps), func(p Permission) bool { return slices.Contains(MemoryPermissions(), p) })
}

type Memory struct {
	ID        string            `json:"id"`
	Scope     string            `json:"scope"`
	OwnerID   string            `json:"owner_id"`
	TeamID    string            `json:"team_id,omitempty"`
	Title     string            `json:"title"`
	Content   string            `json:"content"`
	Tags      map[string]string `json:"tags,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}
