package entities

import (
	"slices"
	"strings"
	"testing"
)

func TestAPITokenResourceRoles(t *testing.T) {
	definitions := APITokenRoleDefinitions()
	byID := make(map[string][]Permission, len(definitions))
	for _, role := range definitions {
		if _, exists := byID[role.ID]; exists {
			t.Fatalf("duplicate role %s", role.ID)
		}
		byID[role.ID] = role.Permissions
		if len(role.Permissions) == 0 || slices.Contains(role.Permissions, PermissionAdmin) {
			t.Fatalf("unexpected permissions for %s: %v", role.ID, role.Permissions)
		}
		if !slices.Equal(role.Permissions, APITokenRolePermissions(role.ID)) {
			t.Fatalf("catalog and issuance disagree for %s", role.ID)
		}
	}
	for id, viewer := range byID {
		resource, isViewer := strings.CutSuffix(id, "-viewer")
		if !isViewer {
			continue
		}
		editor := byID[resource+"-editor"]
		if len(editor) <= len(viewer) || !slices.Equal(viewer, editor[:len(viewer)]) {
			t.Errorf("%s editor must add to viewer permissions", resource)
		}
		for _, p := range viewer {
			if slices.Contains(editor[len(viewer):], p) {
				t.Errorf("%s lists %s twice", resource, p)
			}
		}
	}
	if !slices.Contains(byID["schedule-editor"], PermissionScheduleTrigger) ||
		slices.Contains(byID["schedule-viewer"], PermissionScheduleTrigger) {
		t.Fatal("schedule triggering must be an editor operation")
	}
	if !slices.Contains(byID["session-editor"], PermissionSessionStart) ||
		slices.Contains(byID[APITokenRoleSessionTaskRunner], PermissionSessionStart) {
		t.Fatal("session editors can start sessions; task runners cannot")
	}
}
