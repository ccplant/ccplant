package controllers

import (
	"context"
	"net/http"
	"testing"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infra "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDisabledManagerCannotRetireRunner(t *testing.T) {
	ctx := context.Background()
	store := infra.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	token, hash, err := newSessionRunnerToken()
	requireNoError(t, err)
	requireNoError(t, store.CreateManager(ctx, &core.Manager{ID: "manager", Enabled: false, ConnectionTokenHash: hash}))
	requireNoError(t, store.CreateRunner(ctx, &core.Runner{ID: "runner", ManagerID: "manager", Pool: "pool"}))
	c := NewSessionPoolController(store, nil)
	response := callSessionPoolHandler(t, c.RetireRunner, http.MethodPost, "/internal/session-managers/manager/runners/runner/retire", nil, map[string]string{"id": "manager", "runnerId": "runner"}, map[string]string{"Authorization": "Bearer " + token})
	if response.Code != http.StatusUnauthorized {
		t.Fatal(response.Code)
	}
	runner, err := store.GetRunner(ctx, "runner")
	requireNoError(t, err)
	if runner.Status != core.RunnerIdle {
		t.Fatal("disabled manager changed runner state")
	}
}
