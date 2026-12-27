package auth

import (
	"context"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestPersonalAPIKeyGrant(t *testing.T) {
	owner := authzscope.Principal{ActorID: "alice", UserID: "alice"}
	request := withAuthenticatedPrincipal(context.Background(), owner, entities.PermissionPersonalAPIKeyRead)
	grant, ok := AuthorizePersonalAPIKeyRead(request)
	if id, matches := grant.Owner(request); !ok || !matches || id != "alice" {
		t.Fatal("owner metadata grant rejected")
	}
	if _, ok := grant.ownerFor(request, entities.PermissionPersonalAPIKeyIssue); ok {
		t.Fatal("metadata grant accepted for issuance")
	}
	other := withAuthenticatedPrincipal(context.Background(), owner, entities.PermissionPersonalAPIKeyRead)
	if _, ok := grant.Owner(other); ok {
		t.Fatal("grant accepted in a different request")
	}
	restricted := withAuthenticatedPrincipal(context.Background(), owner, entities.PermissionSessionDelete)
	if _, ok := AuthorizePersonalAPIKeyRevoke(restricted); ok {
		t.Fatal("session delete authorized personal key revocation")
	}
	delegated := withAuthenticatedPrincipal(context.Background(),
		authzscope.Principal{ActorID: "bob", UserID: "alice"}, entities.PermissionPersonalAPIKeyRead)
	if _, ok := AuthorizePersonalAPIKeyRead(delegated); ok {
		t.Fatal("delegated identity was granted access to a personal key")
	}
}
