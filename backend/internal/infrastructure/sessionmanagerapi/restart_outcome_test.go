package sessionmanagerapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type uncertainRestartManager struct {
	*fakeManager
	portrepos.SessionRestarter
}

func (*uncertainRestartManager) RestartSession(_ context.Context, _, request string, _ *sessionsettings.SessionSettings) error {
	if request == "definite" {
		return errors.New("rejected")
	}
	return errors.Join(portrepos.ErrRestartOutcomeUnknown, errors.New("internal storage detail"))
}
func (*uncertainRestartManager) PauseRequest(context.Context, string, string, *sessionsettings.SessionSettings) error {
	return portrepos.ErrRestartOutcomeUnknown
}
func (*uncertainRestartManager) ReconcileRestart(context.Context, string, string, bool) error {
	return portrepos.ErrRestartOutcomeUnknown
}

func TestRestartUnknownOutcomeHTTP(t *testing.T) {
	handler, err := NewHandler(&uncertainRestartManager{fakeManager: newFakeManager()}, testBearerToken)
	require.NoError(t, err)
	e := echo.New()
	handler.RegisterRoutes(e)
	server := httptest.NewServer(e)
	defer server.Close()
	client, err := NewClient(server.URL, testBearerToken)
	require.NoError(t, err)
	defer func() { require.NoError(t, client.Shutdown(0)) }()
	ctx := t.Context()
	settings := &sessionsettings.SessionSettings{}
	err = client.RestartSession(ctx, "one", "lost", settings)
	require.ErrorIs(t, err, portrepos.ErrRestartOutcomeUnknown)
	require.NotContains(t, err.Error(), "internal storage detail")
	require.ErrorIs(t, client.PauseRequest(ctx, "one", "lost", nil), portrepos.ErrRestartOutcomeUnknown)
	require.ErrorIs(t, client.ReconcileRestart(ctx, "one", "lost", false), portrepos.ErrRestartOutcomeUnknown)
	err = client.RestartSession(ctx, "one", "definite", settings)
	require.True(t, isHTTPStatus(err, http.StatusInternalServerError))
	require.NotErrorIs(t, err, portrepos.ErrRestartOutcomeUnknown)
}
