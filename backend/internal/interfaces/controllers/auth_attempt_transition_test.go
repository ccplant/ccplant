package controllers

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestAuthAttemptTransitionGuards(t *testing.T) {
	for _, status := range []string{
		codexauth.StatusAuthorized, codexauth.StatusDenied, codexauth.StatusFailed, codexauth.StatusCancelled,
	} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			store := newFakeAttemptStore()
			controller := NewCodexDeviceAuthController(nil).WithAttemptStore(store)
			require.NoError(t, store.Create(ctx, &codexauth.Attempt{
				ID: "terminal", Status: status, ExpiresAt: time.Now().Add(-time.Minute),
			}))
			require.NoError(t, controller.cancelAttempt(ctx, "terminal"))
			attempt, ok := controller.loadAttempt(ctx, "terminal")
			require.True(t, ok)
			controller.expireAttempt(ctx, attempt)
			final, err := store.Get(ctx, "terminal")
			require.NoError(t, err)
			require.Equal(t, status, final.Status)
		})
	}
}

func TestAuthAttemptWorkerGuardsAreRechecked(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		deadline    time.Duration
		want        error
	}{
		{"active", "matching", time.Minute, nil},
		{"token binding", "other", time.Minute, codexauth.ErrWorkerToken},
		{"expired", "matching", -time.Minute, codexauth.ErrAttemptConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeAttemptStore()
			controller := NewCodexDeviceAuthController(nil).WithAttemptStore(store)
			hash := sha256.Sum256([]byte("matching"))
			require.NoError(t, store.Create(t.Context(), &codexauth.Attempt{
				ID: "fixture", Status: codexauth.StatusStarting, TokenHash: hash[:], ExpiresAt: time.Now().Add(tc.deadline),
			}))
			attempt, ok := controller.loadAttempt(t.Context(), "fixture")
			require.True(t, ok)
			ctx := authWorkerTestContext(tc.token)
			called := false
			_, err := controller.mutateWorker(ctx, attempt, func(current *codexauth.Attempt) error {
				called = true
				current.Status = codexauth.StatusWaitingForUser
				return nil
			})
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.want == nil, called)
		})
	}
}

func TestAuthAttemptCredentialSaveReservesTransitionAcrossReplicas(t *testing.T) {
	store := newFakeAttemptStore()
	repo := &blockedAuthSave{
		saving: make(chan struct{}),
		resume: make(chan struct{}),
	}
	defer close(repo.resume)
	writer := NewCodexDeviceAuthController(repo).WithAttemptStore(store)
	canceller := NewCodexDeviceAuthController(repo).WithAttemptStore(store)

	hash := sha256.Sum256([]byte("matching"))
	require.NoError(t, store.Create(t.Context(), &codexauth.Attempt{
		ID: "fixture", UserID: "fixture", CredentialName: "fixture", Status: codexauth.StatusWaitingForUser,
		TokenHash: hash[:], ExpiresAt: time.Now().Add(time.Minute),
	}))
	attempt, ok := writer.loadAttempt(t.Context(), "fixture")
	require.True(t, ok)

	finished := make(chan error, 1)
	go func() {
		_, err := writer.recordResult(authWorkerTestContext("matching"), attempt,
			codexauth.Result{Status: codexauth.StatusAuthorized, AuthJSON: []byte("{}")}, sessionsettings.FileTypeCodexAuth)
		finished <- err
	}()
	select {
	case <-repo.saving:
	case err := <-finished:
		t.Fatalf("credential save did not begin: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for credential save")
	}

	require.ErrorIs(t, canceller.cancelAttempt(t.Context(), attempt.ID), codexauth.ErrAttemptConflict)
	repo.resume <- struct{}{}
	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out finalizing credentials")
	}
	require.NoError(t, canceller.cancelAttempt(t.Context(), attempt.ID))
	final, err := store.Get(t.Context(), attempt.ID)
	require.NoError(t, err)
	require.Equal(t, codexauth.StatusAuthorized, final.Status)
	require.False(t, final.Finalizing)
	require.Empty(t, final.TokenHash)
}

func authWorkerTestContext(token string) echo.Context {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	ctx.SetParamNames("attemptId")
	ctx.SetParamValues("fixture")
	return ctx
}

type blockedAuthSave struct {
	fakeCodexCredentialsRepository
	saving chan struct{}
	resume chan struct{}
}

func (r *blockedAuthSave) Save(context.Context, *entities.Credentials) error {
	close(r.saving)
	<-r.resume
	return nil
}

func TestAuthAttemptUncertainCredentialSaveKeepsReservation(t *testing.T) {
	store := newFakeAttemptStore()
	repo := &failingAuthSave{}
	writer := NewCodexDeviceAuthController(repo).WithAttemptStore(store)
	hash := sha256.Sum256([]byte("matching"))
	require.NoError(t, store.Create(t.Context(), &codexauth.Attempt{
		ID: "fixture", UserID: "fixture", CredentialName: "fixture", Status: codexauth.StatusWaitingForUser,
		TokenHash: hash[:], ExpiresAt: time.Now().Add(time.Minute),
	}))
	attempt, ok := writer.loadAttempt(t.Context(), "fixture")
	require.True(t, ok)

	_, err := writer.recordResult(authWorkerTestContext("matching"), attempt,
		codexauth.Result{Status: codexauth.StatusAuthorized, AuthJSON: []byte("{}")}, sessionsettings.FileTypeCodexAuth)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, writer.cancelAttempt(t.Context(), attempt.ID), codexauth.ErrAttemptConflict)
	final, err := store.Get(t.Context(), attempt.ID)
	require.NoError(t, err)
	require.Equal(t, codexauth.StatusWaitingForUser, final.Status)
	require.True(t, final.Finalizing)
}

type failingAuthSave struct {
	fakeCodexCredentialsRepository
}

func (r *failingAuthSave) Save(context.Context, *entities.Credentials) error {
	return context.DeadlineExceeded
}
