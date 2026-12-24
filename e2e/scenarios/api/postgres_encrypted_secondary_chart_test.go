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
			if output, err := exec.CommandContext(t.Context(), helm, missingURL...).CombinedOutput(); err == nil || !kvStoreSchemaError(output) {
				t.Fatalf("expected KV store schema rejection without a secondary database URL: %v\n%s", err, output)
			}
		})
	}
}

func TestPostgresEncryptedPrimaryChart(t *testing.T) {
	const chart = "../../../backend/helm/agentapi-proxy"
	for _, mode := range []string{"standalone", "rollback", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			prefix, envPrefix := "api.kvStore.primary.", "AGENTAPI_KV_STORE_PRIMARY_"
			args := []string{"template", "postgres-primary", chart, "--show-only", "templates/deployment.yaml",
				"--set", "config.sessionCount.enabled=true",
				"--set", "config.sessionCount.backend=postgres",
				"--set", "config.sessionCount.databaseUrlSecretRef.name=session-count-postgres"}
			if mode == "legacy" {
				prefix, envPrefix = "api.kvStore.", "AGENTAPI_KV_STORE_"
			} else {
				args = append(args, "--set", "api.kvStore.backend=")
			}
			if mode == "rollback" {
				args = append(args, "--set", "api.kvStore.secondary.backend=libsql-encrypted",
					"--set", "api.kvStore.secondary.databaseUrlSecretRef.name=rollback-libsql")
			}
			args = append(args, "--set", prefix+"backend=postgres-encrypted")
			helm := envOrDefault("E2E_HELM", "helm")
			output, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
			if err == nil || !kvStoreSchemaError(output) {
				t.Fatalf("expected a schema rejection for a missing PostgreSQL connection: %v\n%s", err, output)
			}
			for _, connection := range []string{"databaseUrlSecretRef.name=example-postgres", "databaseUrl=postgres://postgres.invalid/db"} {
				render := append(append([]string(nil), args...), "--set", prefix+connection)
				output, err = exec.CommandContext(t.Context(), helm, render...).CombinedOutput()
				if err != nil {
					t.Fatalf("render PostgreSQL primary chart: %v\n%s", err, output)
				}
				for _, expected := range []string{
					envPrefix + "BACKEND\n              value: \"postgres-encrypted\"",
					envPrefix + "DATABASE_URL",
					"AGENTAPI_SESSION_COUNT_BACKEND\n              value: \"postgres\"",
					"AGENTAPI_SESSION_COUNT_DATABASE_URL\n              valueFrom:\n                secretKeyRef:\n                  name: \"session-count-postgres\"",
				} {
					if !strings.Contains(string(output), expected) {
						t.Errorf("rendered deployment is missing %q", expected)
					}
				}
				if strings.Contains(string(output), "AGENTAPI_SESSION_COUNT_AUTH_TOKEN") {
					t.Fatal("PostgreSQL session counting should not render a libSQL token")
				}
				if mode == "rollback" && !strings.Contains(string(output), "AGENTAPI_KV_STORE_SECONDARY_BACKEND\n              value: \"libsql-encrypted\"") {
					t.Fatal("rendered deployment is missing the rollback secondary")
				}
			}
		})
	}
}

func kvStoreSchemaError(output []byte) bool {
	message := string(output)
	return strings.Contains(message, "api.kvStore") || strings.Contains(message, "/api/kvStore")
}
