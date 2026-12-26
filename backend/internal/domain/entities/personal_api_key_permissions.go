package entities

import (
	"errors"
	"slices"
)

var (
	ErrPersonalAPIKeyNotFound = errors.New("personal API key not found")
	ErrPersonalAPIKeyConflict = errors.New("personal API key changed concurrently")
)

const (
	PermissionPersonalAPIKeyRevoke Permission = "personal_api_key:revoke"
	PermissionPersonalAPIKeyRead   Permission = "personal_api_key:read"
	PermissionPersonalAPIKeyIssue  Permission = "personal_api_key:issue"
)

// InheritLegacyPersonalAPIKeyPermissions preserves the two operations
// formerly guarded by session:read for existing named tokens.
func InheritLegacyPersonalAPIKeyPermissions(permissions []Permission) []Permission {
	if !slices.Contains(permissions, PermissionSessionRead) {
		return permissions
	}
	result := slices.Clone(permissions)
	for _, permission := range []Permission{PermissionPersonalAPIKeyRead, PermissionPersonalAPIKeyIssue} {
		if !slices.Contains(result, permission) {
			result = append(result, permission)
		}
	}
	return result
}
