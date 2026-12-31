package controllers

import (
	"context"
	esm "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"k8s.io/client-go/kubernetes/fake"
)

func TestESMControlAuthorizesUnifiedManagerConnectionToken(t *testing.T) {
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		t.Fatal(err)
	}
	manager := &core.Manager{ID: "manager-a", Name: "Manager A", Enabled: true, ConnectionTokenHash: tokenHash}
	if err := store.CreateManager(context.Background(), manager); err != nil {
		t.Fatal(err)
	}
	controller := NewESMControlController(nil, nil, store)

	req := httptest.NewRequest(http.MethodGet, "/internal/external-session-manager/control/commands", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	ctx := echo.New().NewContext(req, httptest.NewRecorder())
	managerID, err := controller.authorize(ctx)
	if err != nil || managerID != manager.ID {
		t.Fatalf("authorize() = (%q, %v), want (%q, nil)", managerID, err, manager.ID)
	}

	req = httptest.NewRequest(http.MethodGet, "/internal/external-session-manager/control/commands", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	ctx = echo.New().NewContext(req, httptest.NewRecorder())
	if managerID, err := controller.authorize(ctx); err == nil {
		t.Fatalf("authorize() accepted wrong token for manager %q", managerID)
	}
}

func TestESMControlCommandBoundary(t *testing.T) {
	cmd := esm.Command{ID: "request", ManagerID: "manager", Method: http.MethodGet, Path: "/internal/esm-management/status"}
	if !managementCommand(cmd, "manager") || managementCommand(cmd, "other") {
		t.Fatal("manager target mismatch")
	}
	cmd.SessionID = "session"
	if managementCommand(cmd, "manager") {
		t.Fatal("unexpected session command")
	}
	cmd.SessionID = ""
	cmd.Path = "/api/v1/sessions"
	if managementCommand(cmd, "manager") {
		t.Fatal("session content disclosed")
	}
}

type revokingESMStore struct {
	esm.Store
	revoke func()
}

func (s revokingESMStore) ReadCommands(context.Context, string, string, time.Duration, int64) ([]esm.Command, error) {
	s.revoke()
	return []esm.Command{{ID: "fixture", ManagerID: "manager", Method: http.MethodGet, Path: "/internal/esm-management/status"}}, nil
}
func TestESMControlRechecksLongPoll(t *testing.T) {
	managers := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, hash, err := newSessionRunnerToken()
	requireNoError(t, err)
	m := &core.Manager{ID: "manager", Enabled: true, ConnectionTokenHash: hash}
	requireNoError(t, managers.CreateManager(context.Background(), m))
	controller := NewESMControlController(revokingESMStore{revoke: func() {
		m.Enabled = false
		requireNoError(t, managers.UpdateManager(context.Background(), m))
	}}, nil, managers)
	for _, id := range []string{"other", "manager", ""} {
		m.Enabled = true
		requireNoError(t, managers.UpdateManager(context.Background(), m))
		result := callSessionPoolHandler(t, controller.WaitCommands, http.MethodGet, "/", nil, map[string]string{"managerId": id}, map[string]string{"Authorization": "Bearer " + token})
		if result.Code != http.StatusUnauthorized {
			t.Fatalf("path manager %q: status %d", id, result.Code)
		}
		if m.Enabled != (id == "other") {
			t.Fatalf("unexpected command store access for path manager %q", id)
		}
	}
}

func (s unavailableRegistrationStore) ListManagers(context.Context) ([]*core.Manager, error) {
	return nil, s.err
}

func TestESMControlRegistrationUnavailable(t *testing.T) {
	controller := NewESMControlController(nil, nil, unavailableRegistrationStore{err: context.DeadlineExceeded})
	result := callSessionPoolHandler(t, controller.WaitCommands, http.MethodGet, "/", nil, nil, map[string]string{"Authorization": "Bearer test"})
	if result.Code != http.StatusServiceUnavailable {
		t.Fatal(result.Code)
	}
}
