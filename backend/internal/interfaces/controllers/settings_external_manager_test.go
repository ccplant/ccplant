package controllers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	sessionrunnerinfra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"k8s.io/client-go/kubernetes/fake"
)

func TestUpdateSettingsExternalManagerPoolMembership(t *testing.T) {
	repo := newMockSettingsRepository()
	store := sessionrunnerinfra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	controller := NewSettingsController(repo, nil)
	controller.SetSessionRunnerStore(store)
	e := echo.New()
	ctx := t.Context()
	settings := entities.NewSettings("user1")
	settings.SetExternalSessionManagers([]entities.ExternalSessionManagerEntry{{ID: "manager", Name: "original", HMACSecret: "connected"}})
	require.NoError(t, repo.Save(ctx, settings))
	require.NoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager", Name: "original", Enabled: true}))
	require.NoError(t, store.CreateLogicalPool(ctx, &core.LogicalPool{Name: "shared", Enabled: true}))
	require.NoError(t, store.CreatePoolSupplier(ctx, &core.PoolSupplier{Pool: "shared", ManagerID: "manager", Enabled: true}))

	update := func(managers []ExternalSessionManagerRequest) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"external_session_managers": managers})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, "/settings/user1", bytes.NewReader(data))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		c.SetPath("/settings/:name")
		c.SetParamNames("name")
		c.SetParamValues("user1")
		authenticateShareTest(t, c, createTestUser("user1", false))
		require.NoError(t, controller.UpdateSettings(c))
		require.Equal(t, http.StatusOK, rec.Code)
	}
	update([]ExternalSessionManagerRequest{{ID: "manager", Name: "renamed"}})
	manager, err := store.GetManager(ctx, "manager")
	require.NoError(t, err)
	require.Equal(t, "renamed", manager.Name)
	_, err = store.GetPoolSupplier(ctx, "manager", "shared")
	require.NoError(t, err)

	update([]ExternalSessionManagerRequest{})
	_, err = store.GetManager(ctx, "manager")
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = store.GetPoolSupplier(ctx, "manager", "shared")
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = store.GetLogicalPool(ctx, "shared")
	require.NoError(t, err)
}
