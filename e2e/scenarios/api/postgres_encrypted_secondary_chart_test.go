//go:build e2e

package api_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPostgresEncryptedSecondaryChart(t *testing.T) {
	for _, primary := range []string{"kubernetes", "libsql-encrypted"} {
		t.Run(primary, func(t *testing.T) {
			args := []string{
				"template", "secondary-postgres", "../../../backend/helm/agentapi-proxy",
				"--show-only", "templates/deployment.yaml",
				"--set", "api.kvStore.backend=",
				"--set", "api.kvStore.primary.backend=" + primary,
				"--set", "api.kvStore.primary.databaseUrl=file:///tmp/primary.db",
				"--set", "api.kvStore.secondary.backend=postgres-encrypted",
				"--set", "api.kvStore.secondary.databaseUrlSecretRef.name=secondary-postgres",
				"--set", "api.kvStore.secondary.encryption.activeKeyId=secondary",
				"--set", "api.kvStore.secondary.encryption.keysSecretRef.name=secondary-keys",
			}
			helm := envOrDefault("E2E_HELM", "helm")
			output, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
			if err != nil {
				t.Fatalf("render API chart: %v\n%s", err, output)
			}
			for _, expected := range []string{
				"AGENTAPI_KV_STORE_SECONDARY_BACKEND\n              value: \"postgres-encrypted\"",
				"AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL\n              valueFrom:\n                secretKeyRef:\n                  name: \"secondary-postgres\"",
				"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID\n              value: \"secondary\"",
				"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS\n              valueFrom:\n                secretKeyRef:\n                  name: \"secondary-keys\"",
			} {
				if !strings.Contains(string(output), expected) {
					t.Errorf("rendered deployment is missing %q", expected)
				}
			}
			missingURL := append(args, "--set", "api.kvStore.secondary.databaseUrlSecretRef.name=")
			if output, err := exec.CommandContext(t.Context(), helm, missingURL...).CombinedOutput(); err == nil || !strings.Contains(string(output), "api.kvStore") {
				t.Fatalf("expected KV store schema rejection without a secondary database URL: %v\n%s", err, output)
			}
		})
	}
}
