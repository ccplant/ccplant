package auth

import (
	"context"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestGitHubConnectionGrant(t *testing.T) {
	for _, tc := range []struct {
		name       string
		permission entities.Permission
		admin      bool
		want       bool
	}{
		{"legacy admin only", entities.PermissionAdmin, true, false},
		{"admin operation only", entities.PermissionGitHubUpdate, false, false},
		{"admin and matching operation", entities.PermissionGitHubUpdate, true, true},
		{"admin and different operation", entities.PermissionGitHubRead, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := authzscope.Principal{ActorID: "actor", UserID: "actor"}
			ctx := withAuthenticatedPrincipal(context.Background(), identity, tc.permission)
			actor, _ := AuthenticatedPrincipalFromContext(ctx)
			actor.snapshot.githubConnectionAdmin = tc.admin

			grant, ok := authorizeGitHubConnection(ctx, entities.PermissionGitHubUpdate, "connection")
			if ok != tc.want {
				t.Fatalf("grant issued = %t, want %t", ok, tc.want)
			}
			if !ok {
				return
			}
			if !grant.allows(ctx, entities.PermissionGitHubUpdate, "connection") {
				t.Fatal("grant did not allow the matching request")
			}
			otherRequest := withAuthenticatedPrincipal(context.Background(), identity, tc.permission)
			if grant.allows(otherRequest, entities.PermissionGitHubUpdate, "connection") ||
				grant.allows(ctx, entities.PermissionGitHubRead, "connection") ||
				grant.allows(ctx, entities.PermissionGitHubUpdate, "another-connection") {
				t.Fatal("grant allowed a different request, operation, or connection")
			}
		})
	}
}

func TestGitHubTeamCredentialCannotActAsPersonalIdentity(t *testing.T) {
	identity := authzscope.Principal{ActorID: "bot", TeamIDs: []string{"org/team"}}
	for _, op := range []entities.Permission{entities.PermissionGitHubIdentityLink, entities.PermissionGitHubIdentityList, entities.PermissionGitHubIdentityUnlink, entities.PermissionGitHubRead} {
		ctx := withScopedAuthenticatedPrincipal(t.Context(), identity, true, op)
		actor, _ := AuthenticatedPrincipalFromContext(ctx)
		actor.snapshot.githubConnectionAdmin = true
		if _, ok := authorizeGitHubConnection(ctx, op, "id"); ok {
			t.Fatalf("team credential accepted for %s", op)
		}
	}
}
