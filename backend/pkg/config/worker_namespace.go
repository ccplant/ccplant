package config

import (
	"os"
	"strings"
)

// ResolveKubernetesNamespace selects the same lease namespace on the API and worker.
func ResolveKubernetesNamespace(candidates ...string) string {
	for _, candidate := range candidates {
		if namespace := strings.TrimSpace(candidate); namespace != "" {
			return namespace
		}
	}
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if namespace := strings.TrimSpace(string(data)); namespace != "" {
			return namespace
		}
	}
	return "default"
}

// WorkerLeaseNamespace uses the same election scope as the remote worker.
// Fly deployments set the schedule namespace only on the worker.
// FLY_APP_NAME is injected by Fly, never by an HTTP request.
func (c *Config) WorkerLeaseNamespace() string {
	if name := strings.TrimSpace(c.ScheduleWorker.Namespace); name != "" {
		return name
	}
	env, fly := strings.CutPrefix(os.Getenv("FLY_APP_NAME"), "ccplant-api-")
	// The production worker uses the application's KV namespace for leases.
	if fly && env == "production" {
		return ResolveKubernetesNamespace(c.KVStore.Namespace, c.KubernetesSession.Namespace)
	}
	if fly && (env == "dev" || env == "pentest" || strings.HasPrefix(env, "pr-")) {
		return "ccplant-fly-" + env
	}
	return ResolveKubernetesNamespace(c.KubernetesSession.Namespace)
}
