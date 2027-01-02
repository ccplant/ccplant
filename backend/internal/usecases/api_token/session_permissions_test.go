package api_token

import (
	"errors"
	"slices"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func TestSessionIndividualPermissions(t *testing.T) {
	var catalog *RoleCatalog
	const detach = entities.PermissionProfileSecretDetach
	allow := func(p entities.Permission) bool { return true }
	for _, tc := range []struct {
		ids  []string
		want []entities.Permission
	}{
		{[]string{string(detach)}, []entities.Permission{detach}},
		{[]string{"settings-secret-editor", string(detach)}, entities.APITokenRolePermissions("settings-secret-editor")},
	} {
		got, err := catalog.sessionGrants(t.Context(), tc.ids, allow)
		if err != nil || !slices.Equal(got, tc.want) || !slices.Contains(got, detach) {
			t.Fatalf("grants %v: got %v, %v", tc.ids, got, err)
		}
	}
	if slices.Contains(entities.APITokenRolePermissions("settings-secret-viewer"), detach) {
		t.Fatal("viewer must not detach")
	}
	for _, ids := range [][]string{{"settings-secret-editor"}, {"session-viewer", string(detach)}} {
		if _, err := catalog.sessionGrants(t.Context(), ids, func(p entities.Permission) bool { return p != detach }); !errors.Is(err, auth.ErrAPITokenDenied) {
			t.Fatalf("expected delegation denial for %v: %v", ids, err)
		}
	}
	for _, id := range []string{"admin", "session_profile:unknown"} {
		if _, err := catalog.sessionGrants(t.Context(), []string{id}, allow); err == nil {
			t.Fatalf("accepted %s", id)
		}
	}
}
