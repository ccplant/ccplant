package config

import "testing"

func TestProductionWorkerLeaseNamespace(t *testing.T) {
	var c Config
	c.KVStore.Namespace = "agentapi-ui"
	t.Setenv("FLY_APP_NAME", "ccplant-api-production")
	if got := c.WorkerLeaseNamespace(); got != "agentapi-ui" {
		t.Fatalf("production lease namespace = %q", got)
	}
	c.ScheduleWorker.Namespace = "explicit"
	if got := c.WorkerLeaseNamespace(); got != "explicit" {
		t.Fatalf("explicit lease namespace = %q", got)
	}
}

func TestWorkerLeaseNamespace(t *testing.T) {
	var c Config
	c.KubernetesSession.Namespace = "cluster"
	for app, want := range map[string]string{"ccplant-api-pr-42": "ccplant-fly-pr-42", "ccplant-api-dev": "ccplant-fly-dev", "ccplant-api-pentest": "ccplant-fly-pentest", "ccplant-api-production": "cluster", "": "cluster"} {
		t.Setenv("FLY_APP_NAME", app)
		if got := c.WorkerLeaseNamespace(); got != want {
			t.Errorf("app %s got %s want %s", app, got, want)
		}
	}
	t.Setenv("FLY_APP_NAME", "ccplant-api-pr-42")
	c.ScheduleWorker.Namespace = "dedicated"
	if c.WorkerLeaseNamespace() != "dedicated" {
		t.Fatal("explicit worker namespace ignored")
	}
}
