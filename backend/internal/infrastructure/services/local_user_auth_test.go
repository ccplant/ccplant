package services

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"slices"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type localUserRepoStub struct{ user *entities.LocalUser }

func (r localUserRepoStub) Create(context.Context, *entities.LocalUser) error { return nil }
func (r localUserRepoStub) GetByUsername(_ context.Context, username string) (*entities.LocalUser, error) {
	if r.user == nil || r.user.Username != username {
		return nil, entities.ErrLocalUserNotFound
	}
	return r.user, nil
}
func (r localUserRepoStub) LookupForAuthentication(_ context.Context, id entities.UserID) (*entities.LocalUser, error) {
	if r.user == nil || r.user.ID != id {
		return nil, entities.ErrLocalUserNotFound
	}
	return r.user, nil
}
func (r localUserRepoStub) TransitionStatus(context.Context, entities.UserID, entities.UserStatus, entities.UserStatus) (*entities.LocalUser, error) {
	return nil, errors.New("not implemented")
}
func (r localUserRepoStub) Delete(context.Context, entities.UserID) error { return nil }

func TestSimpleAuthServiceAuthenticatesPersistedLocalUser(t *testing.T) {
	local, err := entities.NewLocalUser("alice", "Alice", "", entities.RoleUser, "admin")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewSimpleAuthService()
	svc.SetLocalUserRepository(localUserRepoStub{user: local})
	token := entities.NewAPIToken("tok", "apt_local", "apt_loca", "initial", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionSessionCreate}, nil, "admin")
	if err := svc.LoadAPIToken(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ValidateAPIKey(context.Background(), "apt_local")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != local.ID || got.Username() != "alice" || !got.HasPermission(entities.PermissionSessionCreate) || got.IsAdmin() {
		t.Fatalf("unexpected authenticated user: id=%s username=%s roles=%v", got.ID(), got.Username(), got.Roles())
	}
}

func TestSimpleAuthServiceDoesNotGrantAdminRoleWithoutAdminPermission(t *testing.T) {
	local, _ := entities.NewLocalUser("operator", "Operator", "", entities.RoleAdmin, "admin")
	svc := NewSimpleAuthService()
	svc.SetLocalUserRepository(localUserRepoStub{user: local})
	token := entities.NewAPIToken("tok", "apt_limited", "apt_limi", "limited", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionSessionRead}, nil, "admin")
	_ = svc.LoadAPIToken(context.Background(), token)
	got, err := svc.ValidateAPIKey(context.Background(), "apt_limited")
	if err != nil {
		t.Fatal(err)
	}
	if got.IsAdmin() || got.HasPermission(entities.PermissionAdmin) {
		t.Fatal("limited token gained admin privileges")
	}
}

func TestSimpleAuthServiceRejectsSuspendedPersistedLocalUser(t *testing.T) {
	local, _ := entities.NewLocalUser("suspended", "Suspended", "", entities.RoleUser, "admin")
	local.Status = entities.UserStatusSuspended
	svc := NewSimpleAuthService()
	svc.SetLocalUserRepository(localUserRepoStub{user: local})
	token := entities.NewAPIToken("tok", "apt_suspended", "apt_susp", "existing", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionSessionRead}, nil, "admin")
	_ = svc.LoadAPIToken(context.Background(), token)
	if _, err := svc.ValidateAPIKey(context.Background(), "apt_suspended"); err == nil {
		t.Fatal("suspended user's existing token authenticated")
	}
}

func TestAPITokenShareAdminCompatibility(t *testing.T) {
	local, err := entities.NewLocalUser("operator", "Operator", "", entities.RoleAdmin, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []bool{false, true} {
		svc := NewSimpleAuthService()
		svc.SetLocalUserRepository(localUserRepoStub{user: local})
		token := entities.NewAPIToken("tok", "apt_share", "apt_shar", "test", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionAdmin}, nil, "admin")
		if legacy {
			token.MarkLegacySharePermissions()
		}
		if err := svc.LoadAPIToken(context.Background(), token); err != nil {
			t.Fatal(err)
		}
		got, err := svc.ValidateAPIKey(context.Background(), "apt_share")
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range entities.SharePermissions() {
			if got.HasPermission(op) != legacy {
				t.Fatalf("legacy=%v, unexpected permission %s", legacy, op)
			}
		}
	}
}

func TestLocalUserLegacyAdminOperations(t *testing.T) {
	for _, role := range []entities.Role{entities.RoleAdmin, entities.RoleUser} {
		u, err := entities.NewLocalUser("fixture", "", "", role, "admin")
		require.NoError(t, err)
		for _, legacy := range []bool{false, true} {
			rec := &apiTokenRecord{scope: entities.APITokenScopeUser, userID: u.ID, permissions: []entities.Permission{entities.PermissionAdmin}, legacyLocalUserPermissions: legacy}
			actor, err := validateAPITokenRecord(context.Background(), rec, localUserRepoStub{user: u}, time.Now())
			require.NoError(t, err)
			for _, p := range entities.LocalUserPermissions() {
				require.Equal(t, legacy && role == entities.RoleAdmin && slices.Contains(entities.LegacyLocalUserAdminPermissions(), p), actor.HasPermission(p), string(p))
			}
		}
	}
}

func TestAPITokenManagementLegacyAdmin(t *testing.T) {
	local, err := entities.NewLocalUser("operator", "Operator", "", entities.RoleAdmin, "admin")
	require.NoError(t, err)
	for _, legacy := range []bool{true, false} {
		svc := NewSimpleAuthService()
		svc.SetLocalUserRepository(localUserRepoStub{user: local})
		token := entities.NewAPIToken("tok", "fixture-token", "fixture", "management", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionAdmin, entities.PermissionAPITokenList}, nil, "admin")
		if legacy {
			token.MarkLegacyAPITokenPermissions()
		}
		require.NoError(t, svc.LoadAPIToken(context.Background(), token))
		user, err := svc.ValidateAPIKey(context.Background(), token.Secret())
		require.NoError(t, err)
		require.True(t, user.IsAdmin())
		for _, op := range entities.APITokenPermissions() {
			require.Equal(t, legacy || op == entities.PermissionAPITokenList, user.HasPermission(op), string(op))
		}
	}
}

func TestAPITokenSettingsLegacyAdmin(t *testing.T) {
	local, err := entities.NewLocalUser("operator", "Operator", "", entities.RoleAdmin, "admin")
	require.NoError(t, err)
	for _, legacy := range []bool{true, false} {
		svc := NewSimpleAuthService()
		svc.SetLocalUserRepository(localUserRepoStub{user: local})
		token := entities.NewAPIToken("tok", "fixture-token", "fixture", "settings", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionAdmin, entities.PermissionSettingsRead}, nil, "admin")
		if legacy {
			token.MarkLegacySettingsPermissions()
		}
		require.NoError(t, svc.LoadAPIToken(context.Background(), token))
		user, err := svc.ValidateAPIKey(context.Background(), token.Secret())
		require.NoError(t, err)
		require.True(t, user.IsAdmin())
		for _, op := range entities.SettingsPermissions() {
			require.Equal(t, legacy || op == entities.PermissionSettingsRead, user.HasPermission(op), string(op))
		}
	}
}

func TestSessionPoolLegacyAdmin(t *testing.T) {
	local, err := entities.NewLocalUser("operator", "Operator", "", entities.RoleAdmin, "admin")
	require.NoError(t, err)
	for _, legacy := range []bool{true, false} {
		svc := NewSimpleAuthService()
		svc.SetLocalUserRepository(localUserRepoStub{user: local})
		token := entities.NewAPIToken("tok", "fixture-token", "fixture", "management", entities.APITokenScopeUser, local.ID, "", []entities.Permission{entities.PermissionAdmin, entities.PermissionSessionPoolList}, nil, "admin")
		if legacy {
			token.MarkLegacySessionPoolPermissions()
		}
		require.NoError(t, svc.LoadAPIToken(context.Background(), token))
		user, err := svc.ValidateAPIKey(context.Background(), token.Secret())
		require.NoError(t, err)
		require.True(t, user.IsAdmin())
		for _, op := range entities.SessionPoolPermissions() {
			require.Equal(t, legacy || op == entities.PermissionSessionPoolList, user.HasPermission(op), string(op))
		}
	}
}
