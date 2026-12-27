package auth

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

func TestCredentialGrant(t *testing.T) {
	p := authzscope.Principal{ActorID: "me", UserID: "me", TeamIDs: []string{"team"}}
	for _, op := range entities.CredentialPermissions() {
		issue := func() context.Context { return withAuthenticatedPrincipal(context.Background(), p, op) }
		ctx := issue()
		for _, name := range []string{"me", "team", "other", ""} {
			grant, ok := AuthorizeCredentials(ctx, name, op)
			if ok != (name == "me" || name == "team") {
				t.Fatalf("scope %s %s", name, op)
			}
			if !ok {
				continue
			}
			bound := grant.Bind(ctx)
			if !CredentialGranted(bound, name, op) || CredentialGranted(grant.Bind(issue()), name, op) || CredentialGranted(bound, "other", op) {
				t.Fatal("grant binding")
			}
			for _, other := range entities.CredentialPermissions() {
				if other != op && CredentialGranted(bound, name, other) {
					t.Fatal("operation replay")
				}
			}
			canceled, cancel := context.WithCancel(bound)
			cancel()
			if CredentialGranted(canceled, name, op) {
				t.Fatal("canceled grant")
			}
		}
		service := withScopedAuthenticatedPrincipal(context.Background(), p, true, op)
		if _, ok := AuthorizeCredentials(service, "me", op); ok {
			t.Fatal("service personal scope")
		}
		if _, ok := AuthorizeCredentials(service, "team", op); !ok {
			t.Fatal("service team")
		}
	}
	ctx := withAuthenticatedPrincipal(context.Background(), p, entities.PermissionSessionCreate)
	if CredentialGranted(CredentialRuntimeContext(ctx, "me"), "me", entities.PermissionCredentialsUse) {
		t.Fatal("runtime elevated HTTP principal")
	}
}

func TestCredentialGrantNeedsEvidence(t *testing.T) {
	ctx := context.Background()
	use := func(ctx context.Context, name string) bool {
		return CredentialGranted(CredentialRuntimeContext(ctx, name), name, entities.PermissionCredentialsUse)
	}
	if use(ctx, "alice") {
		t.Fatal("owner string authorized runtime")
	}
	alloc := &sessionallocation.AllocationRequest{SessionID: "session", Request: &entities.RunServerRequest{UserID: "alice"}, Status: sessionallocation.StatusPending}
	if use(WithCredentialAllocation(ctx, alloc), "alice") {
		t.Fatal("pending allocation")
	}
	alloc.Status = sessionallocation.StatusAllocating
	bound := WithCredentialAllocation(ctx, alloc)
	if !use(bound, "alice") || use(bound, "bob") {
		t.Fatal("allocation target")
	}
	if _, ok := AuthorizeCredentials(bound, "alice", entities.PermissionCredentialsWrite); ok {
		t.Fatal("runtime write")
	}
	hash := sha256.Sum256([]byte("fixture"))
	attempt := &codexauth.Attempt{ID: "attempt", UserID: "alice", CredentialName: "alice", TokenHash: hash[:]}
	if _, ok := CredentialAttemptContext(ctx, attempt, "attempt", "fixture"); ok {
		t.Fatal("unreserved attempt")
	}
	attempt.Finalizing = true
	if _, ok := CredentialAttemptContext(ctx, attempt, "other", "fixture"); ok {
		t.Fatal("other attempt")
	}
	if _, ok := CredentialAttemptContext(ctx, attempt, "attempt", "wrong"); ok {
		t.Fatal("wrong token")
	}
	result, ok := CredentialAttemptContext(ctx, attempt, "attempt", "fixture")
	if !ok || !CredentialGranted(result, "alice", entities.PermissionCredentialsWrite) || CredentialGranted(result, "bob", entities.PermissionCredentialsWrite) || use(result, "alice") {
		t.Fatal("attempt grant")
	}
}

func TestCredentialPrincipalDoesNotNormalizeOwner(t *testing.T) {
	for _, member := range []bool{true, false} {
		user := entities.NewGitHubUser("acme-platform", "alice", "", nil)
		user.SetResolvedTeamIDs(nil)
		if member {
			user.SetResolvedTeamIDs([]string{"acme/platform"})
		}
		c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/credentials/acme-platform", nil), httptest.NewRecorder())
		attachStoragePrincipal(c, buildAuthorizationContext(user))
		for _, op := range entities.CredentialPermissions() {
			if _, ok := AuthorizeCredentials(c.Request().Context(), "acme-platform", op); !ok {
				t.Fatal("personal access")
			}
			if _, ok := AuthorizeCredentials(c.Request().Context(), "acme/platform", op); ok != member {
				t.Fatal("membership mismatch")
			}
		}
	}
}
