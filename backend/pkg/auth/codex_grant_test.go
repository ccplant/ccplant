package auth

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

func TestCodexAttemptBinding(t *testing.T) {
	p := authzscope.Principal{ActorID: "u", UserID: "u", TeamIDs: []string{"red"}}
	actor := withAuthenticatedPrincipal(t.Context(), p, entities.CodexPermissions()...)
	create, ok := AuthorizeCodex(actor, entities.PermissionCodexCreate, "u", "", "team", "red", "manager")
	require.True(t, ok)
	_, ok = AuthorizeCodex(actor, entities.PermissionCodexCreate, "u", "", "team", "blue", "manager")
	require.False(t, ok)
	_, ok = AuthorizeCodex(withScopedAuthenticatedPrincipal(t.Context(), p, true, entities.CodexPermissions()...), entities.PermissionCodexCreate, "u", "", "user", "u", "manager")
	require.False(t, ok)
	sum := sha256.Sum256([]byte("test"))
	a := codexauth.Attempt{ID: "id", UserID: "u", Scope: "team", CredentialName: "red", ManagerID: "manager", TokenHash: sum[:], Status: codexauth.StatusStarting, ExpiresAt: time.Now().Add(time.Minute)}
	create, ok = BindCodexAttempt(create, &a)
	require.True(t, ok)
	require.True(t, CodexCreateAllowed(create, &a))
	require.False(t, CodexCreateAllowed(withAuthenticatedPrincipal(create, p, entities.CodexPermissions()...), &a))
	w := codexauth.WorkloadRequest{AttemptID: a.ID, ManagerID: a.ManagerID, SubjectType: a.Scope, SubjectID: a.CredentialName, ExpiresAt: a.ExpiresAt, Token: "test", Provider: "codex"}
	require.True(t, CodexDispatchAllowed(create, w))
	w.ManagerID = "other"
	require.False(t, CodexDispatchAllowed(create, w))
	read, ok := AuthorizeCodex(actor, entities.PermissionCodexRead, "u", "id", "", "", "")
	require.True(t, ok)
	read, ok = BindCodexAttempt(read, &a)
	require.True(t, ok)
	require.False(t, CodexLatestAllowed(read, "u"))
	require.False(t, CodexCreateAllowed(read, &a))
	next := a
	next.Status = codexauth.StatusCancelled
	require.False(t, CodexTransitionAllowed(read, &a, &next))
	cancel, ok := AuthorizeCodex(actor, entities.PermissionCodexCancel, "u", "id", "", "", "")
	require.True(t, ok)
	cancel, ok = BindCodexAttempt(cancel, &a)
	require.True(t, ok)
	require.True(t, CodexTransitionAllowed(cancel, &a, &next))
	for _, mutate := range []func(*codexauth.Attempt){
		func(b *codexauth.Attempt) { b.UserID = "other" }, func(b *codexauth.Attempt) { b.ID = "other" }, func(b *codexauth.Attempt) { b.ManagerID = "other" }, func(b *codexauth.Attempt) { b.CredentialName = "blue" }, func(b *codexauth.Attempt) { b.ExpiresAt = time.Now() }} {
		b := a
		mutate(&b)
		require.False(t, CodexMutationAllowed(cancel, &b))
	}
	worker, ok := BindCodexAttempt(CodexWorkerLookup(t.Context(), "id", "test", false), &a)
	require.True(t, ok)
	next.Status = codexauth.StatusWaitingForUser
	require.True(t, CodexTransitionAllowed(worker, &a, &next))
	next.Status = codexauth.StatusDenied
	require.False(t, CodexTransitionAllowed(worker, &a, &next))
	_, ok = BindCodexAttempt(CodexWorkerLookup(t.Context(), "id", "wrong", true), &a)
	require.False(t, ok)
	ended, stop := context.WithCancel(cancel)
	stop()
	require.False(t, CodexMutationAllowed(ended, &a))
}

func TestAntigravityAuthOperationBinding(t *testing.T) {
	principal := authzscope.Principal{ActorID: "owner", UserID: "owner", TeamIDs: []string{"team"}}
	actor := withAuthenticatedPrincipal(t.Context(), principal, entities.AntigravityPermissions()...)
	_, ok := AuthorizeCodex(actor, entities.PermissionAntigravityRead, "owner", "aga-test", "", "", "")
	require.False(t, ok)
	_, ok = AuthorizeAntigravity(actor, entities.PermissionAntigravityCreate, "owner", "", "team", "outside", "manager")
	require.False(t, ok)
	create, ok := AuthorizeAntigravity(actor, entities.PermissionAntigravityCreate, "owner", "", "team", "team", "manager")
	require.True(t, ok)
	digest := sha256.Sum256([]byte("fixture"))
	a := codexauth.Attempt{ID: "aga-test", UserID: "owner", CredentialName: "team", Scope: "team", ManagerID: "manager", ExpiresAt: time.Now().Add(time.Minute), Status: codexauth.StatusStarting, TokenHash: digest[:]}
	create, ok = BindCodexAttempt(create, &a)
	require.True(t, ok)
	w := codexauth.WorkloadRequest{AttemptID: a.ID, SubjectType: a.Scope, SubjectID: a.CredentialName, Token: "fixture", ManagerID: a.ManagerID, ExpiresAt: a.ExpiresAt, Provider: "antigravity"}
	require.True(t, CodexDispatchAllowed(create, w))
	w.Provider = "codex"
	require.False(t, CodexDispatchAllowed(create, w))
	w.Provider = "antigravity"
	w.ManagerID = "wrong"
	require.False(t, CodexDispatchAllowed(create, w))
	a.Status = codexauth.StatusWaitingForUser
	input, ok := AuthorizeAntigravity(actor, entities.PermissionAntigravityInput, "owner", a.ID, "", "", "")
	require.True(t, ok)
	input, ok = BindCodexAttempt(input, &a)
	require.True(t, ok)
	input, ok = BindAntigravityInput(input, "fixture input")
	require.True(t, ok)
	next := a
	next.Input = "fixture input"
	next.InputVersion++
	require.True(t, CodexTransitionAllowed(input, &a, &next))
	stale := next
	stale.InputVersion++
	require.False(t, CodexTransitionAllowed(input, &next, &stale))
	next.Input = "changed"
	require.False(t, CodexTransitionAllowed(input, &a, &next))
	changed := a
	changed.ManagerID = "different"
	require.False(t, CodexMutationAllowed(input, &changed))
	for _, operation := range []AntigravityWorkerOperation{AntigravityInput, AntigravityChallenge, AntigravityResult} {
		worker, valid := BindCodexAttempt(AntigravityWorkerLookup(t.Context(), a.ID, "fixture", operation), &a)
		require.True(t, valid)
		require.False(t, AttemptProviderAllowed(worker, "codex"))
		require.False(t, CodexMutationAllowed(worker, &changed))
		next = a
		next.Finalizing = true
		require.Equal(t, operation == AntigravityResult, CodexTransitionAllowed(worker, &a, &next))
		next = a
		next.Challenge.Transcript = "repeat"
		require.Equal(t, operation == AntigravityChallenge, CodexTransitionAllowed(worker, &a, &next))
		_, valid = BindCodexAttempt(AntigravityWorkerLookup(t.Context(), a.ID, "wrong", operation), &a)
		require.False(t, valid)
	}
}
