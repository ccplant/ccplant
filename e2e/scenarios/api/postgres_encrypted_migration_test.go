//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
	_ "modernc.org/sqlite"
)

func TestPostgreSQLEncryptedMigration(t *testing.T) {
	namespace := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	apiImage := os.Getenv("E2E_API_IMAGE")
	if namespace == "" || apiImage == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_API_IMAGE are required")
	}
	if !strings.Contains(apiImage, "@sha256:") {
		t.Fatal("E2E_API_IMAGE must use an immutable sha256 digest")
	}
	for _, schema := range []string{"plain", "partitioned", "renamed-partitioned"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			testPostgreSQLEncryptedMigration(t, namespace, apiImage, schema)
		})
	}
}

func TestPostgreSQLDatabaseMigration(t *testing.T) {
	namespace, apiImage := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"), os.Getenv("E2E_API_IMAGE")
	if namespace == "" || !strings.Contains(apiImage, "@sha256:") {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and digest-pinned E2E_API_IMAGE are required")
	}
	testPostgreSQLEncryptedMigration(t, namespace, apiImage, "database")
}

func testPostgreSQLEncryptedMigration(t *testing.T, namespace, apiImage, schema string) {
	t.Helper()
	name := apitest.UniqueName()
	sourceDB := filepath.Join(t.TempDir(), "source.db")
	createEncryptedLibSQLFixture(t, sourceDB)
	databaseMode := schema == "database"
	if databaseMode {
		createStatisticsMigrationFixture(t, sourceDB)
		writeEncryptedLibSQLFixture(t, sourceDB, "other", "dedicated-settings", true)
	}
	fixture, err := os.ReadFile(sourceDB)
	if err != nil {
		t.Fatal(err)
	}
	kube := func(ctx context.Context, input string, args ...string) (string, error) {
		cmd := apitest.KubectlCommand(ctx, namespace, args...)
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}
	manifest := fmt.Sprintf(`
apiVersion: v1
kind: Secret
metadata:
  name: %[1]s-fixture
type: Opaque
data:
  source.db: %[2]s
---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s-postgres
  labels:
    app: %[1]s-postgres
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  containers:
    - name: postgres
      image: postgres:17-alpine
      env:
        - {name: POSTGRES_DB, value: ccplant}
        - {name: POSTGRES_USER, value: ccplant}
        - {name: POSTGRES_PASSWORD, value: e2e-password}
      readinessProbe:
        exec: {command: ["pg_isready", "-h", "127.0.0.1", "-U", "ccplant", "-d", "ccplant"]}
        periodSeconds: 2
---
apiVersion: v1
kind: Service
metadata:
  name: %[1]s-postgres
spec:
  selector: {app: %[1]s-postgres}
  ports:
    - {name: postgres, port: 5432, targetPort: 5432}
`, name, base64.StdEncoding.EncodeToString(fixture))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		_, cleanupErr := kube(ctx, "", "delete", "pod/"+name+"-verify", "pod/"+name+"-postgres", "service/"+name+"-postgres", "secret/"+name+"-fixture", "--ignore-not-found", "--timeout=40s")
		if cleanupErr != nil {
			t.Error(cleanupErr)
		}
	})
	if _, err := kube(t.Context(), manifest, "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if _, err := kube(t.Context(), "", "wait", "--for=condition=Ready", "pod/"+name+"-postgres", "--timeout=2m"); err != nil {
		t.Fatal(err)
	}
	legacySchema := `
CREATE TABLE agentapi_kv (
  kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
  version BIGINT NOT NULL, value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
  owner_scope TEXT NOT NULL, metadata JSONB NOT NULL,
  PRIMARY KEY (kind, namespace, key)
);`
	partitioned := schema != "plain"
	if partitioned {
		legacySchema = strings.Replace(legacySchema, "kind TEXT NOT NULL", "resource_table TEXT NOT NULL DEFAULT 'agentapi_kv_unclassified', kind TEXT NOT NULL", 1)
		legacySchema = strings.Replace(legacySchema, "PRIMARY KEY (kind, namespace, key)\n);", "PRIMARY KEY (kind, namespace, key, resource_table)\n) PARTITION BY LIST (resource_table);", 1)
		legacySchema += `
CREATE TABLE agentapi_kv_unclassified PARTITION OF agentapi_kv FOR VALUES IN ('agentapi_kv_unclassified');
CREATE TABLE agentapi_settings PARTITION OF agentapi_kv FOR VALUES IN ('agentapi_settings');
`
	}
	legacySchema += `
INSERT INTO agentapi_kv (kind, namespace, key, version, value, updated_at, owner_scope, metadata) VALUES
  ('secret', 'legacy', 'settings', 7, decode('deadbeef', 'hex'), '2026-01-01T00:00:00Z', 'legacy-owner',
   '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/settings":"true"}}'),
  ('secret', 'legacy', 'ccplant-audit-event', 3, decode('aa', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{}}'),
  ('secret', 'legacy', 'delivery', 4, decode('bb', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{"agentapi.proxy/webhook-delivery":"true"}}'),
  ('configmap', 'legacy', 'esm-command', 5, decode('cc', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{"agentapi.proxy/type":"esm-command"}}'),
  ('secret', 'legacy', 'github-broker-record', 8, decode('ee', 'hex'), '2026-01-01T00:00:00Z', '',
   '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.ccplant.io/github-broker-lease":"true","agentapi.ccplant.io/session-id-hash":"abcd"}}'),
  ('configmap', 'legacy', 'sandbox-domains-record', 9, decode('ff', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{"agentapi.proxy/type":"sandbox-domains"}}'),
  ('configmap', 'legacy', 'ttl-v2', 6, decode('dd', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{"agentapi.proxy/session-ttl-deletion":"v2"}}'),
  ('configmap', 'legacy', 'unclassified', 2, decode('beef', 'hex'), '2026-01-01T00:00:00Z', '', '{"labels":{}}');

CREATE TABLE agentapi_secrets (
  namespace TEXT NOT NULL, key TEXT NOT NULL, version BIGINT NOT NULL,
  value BYTEA NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
  owner_scope TEXT NOT NULL, metadata JSONB NOT NULL, PRIMARY KEY (namespace, key)
);
INSERT INTO agentapi_secrets VALUES
  ('legacy', 'agentapi-context-template-workspace', 11, decode('abcd', 'hex'),
   '2026-01-01T00:00:00Z', 'workspace-owner',
   '{"labels":{"agentapi.proxy/context-template":"true"}}');
`
	if partitioned {
		legacySchema += "UPDATE agentapi_kv SET resource_table = 'agentapi_settings' WHERE key = 'settings';"
	}
	if schema == "renamed-partitioned" {
		legacySchema += "ALTER TABLE agentapi_kv RENAME TO agentapi_records;"
	}
	migrationFlags := "-n e2e"
	if databaseMode {
		migrationFlags = "--mode=database --writers-stopped"
	} else if _, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-v", "ON_ERROR_STOP=1", "-c", legacySchema); err != nil {
		t.Fatal(err)
	}
	postgresURL := fmt.Sprintf("postgres://ccplant:e2e-password@%s-postgres:5432/ccplant?sslmode=disable", name)
	verifyManifest := fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s-verify
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  initContainers:
    - name: fixture
      image: %[2]q
      command: ["/bin/sh", "-ec"]
      args: ["cp /fixture/source.db /work/source.db"]
      volumeMounts:
        - {name: fixture, mountPath: /fixture, readOnly: true}
        - {name: work, mountPath: /work}
  containers:
    - name: verify
      image: %[2]q
      command: ["/bin/sh", "-ec"]
      args:
        - |
          set -eu
          bin=/usr/local/bin/ccplant-server
          migrate_to_postgres() {
            "$bin" kv-store migrate "$@" \
              --primary-backend libsql-encrypted --primary-database-url file:///work/source.db \
              --primary-encryption-provider local --primary-encryption-active-key-id source \
              --primary-encryption-keys-json '{"source":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}' \
              --secondary-backend postgres-encrypted --secondary-database-url "$POSTGRES_URL" \
              --encryption-provider local --encryption-active-key-id postgres \
              --encryption-keys-json '{"postgres":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}'
          }
          migrate_to_postgres %[4]s
          if [ "%[4]s" = "--mode=database --writers-stopped" ]; then
            migrate_to_postgres %[4]s --replace-destination
          fi
          "$bin" kv-store verify -n e2e \
            --primary-backend libsql-encrypted --primary-database-url file:///work/source.db \
            --primary-encryption-provider local --primary-encryption-active-key-id source \
            --primary-encryption-keys-json '{"source":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}' \
            --secondary-backend postgres-encrypted --secondary-database-url "$POSTGRES_URL" \
            --secondary-encryption-provider local --secondary-encryption-active-key-id postgres \
            --secondary-encryption-keys-json '{"postgres":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}'
          "$bin" kv-store migrate -n e2e \
            --primary-backend postgres-encrypted --primary-database-url "$POSTGRES_URL" \
            --primary-encryption-provider local --primary-encryption-active-key-id postgres \
            --primary-encryption-keys-json '{"postgres":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}' \
            --secondary-backend libsql-encrypted --secondary-database-url file:///work/roundtrip.db \
            --encryption-provider local --encryption-active-key-id roundtrip \
            --encryption-keys-json '{"roundtrip":"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="}'
          "$bin" kv-store verify -n e2e \
            --primary-backend postgres-encrypted --primary-database-url "$POSTGRES_URL" \
            --primary-encryption-provider local --primary-encryption-active-key-id postgres \
            --primary-encryption-keys-json '{"postgres":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}' \
            --secondary-backend libsql-encrypted --secondary-database-url file:///work/roundtrip.db \
            --secondary-encryption-provider local --secondary-encryption-active-key-id roundtrip \
            --secondary-encryption-keys-json '{"roundtrip":"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="}'
          echo verified-postgres-encrypted-roundtrip
      env:
        - {name: POSTGRES_URL, value: %[3]q}
      volumeMounts:
        - {name: work, mountPath: /work}
  volumes:
    - name: fixture
      secret: {secretName: %[1]s-fixture}
    - name: work
      emptyDir: {}
`, name, apiImage, postgresURL, migrationFlags)
	if _, err := kube(t.Context(), verifyManifest, "create", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	if _, err := kube(t.Context(), "", "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/"+name+"-verify", "--timeout=4m"); err != nil {
		logs, _ := kube(t.Context(), "", "logs", name+"-verify", "--all-containers=true")
		t.Fatalf("encrypted migration pod failed: %v: %s", err, logs)
	}
	logs, err := kube(t.Context(), "", "logs", name+"-verify", "-c", "verify")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, "verified-postgres-encrypted-roundtrip") {
		t.Fatalf("roundtrip marker missing: %s", logs)
	}
	raw, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-Atc",
		`SELECT tableoid::regclass || ':' || (convert_from(value, 'UTF8')::jsonb->>'format') || ':' || (convert_from(value, 'UTF8')::jsonb->>'key_id') FROM agentapi_settings WHERE namespace='e2e' AND key='e2e-settings'`)
	if err != nil {
		t.Fatal(err)
	}
	if raw != "agentapi_settings:agentapi-kv-envelope/v1:postgres" {
		t.Fatalf("expected the PostgreSQL settings table and encrypted envelope, got %q", raw)
	}
	if databaseMode {
		stats, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-Atc",
			`SELECT (SELECT input_tokens FROM agentapi_usage_events WHERE event_id='usage-1'),
           (SELECT pool FROM agentapi_session_count_dimensions WHERE principal_id='principal'),
           (SELECT status FROM agentapi_session_status_events WHERE event_id='status-1'),
           (SELECT version FROM agentapi_settings WHERE namespace='other' AND key='dedicated-settings')`)
		if err != nil || stats != "4294967296|pool|running|17" {
			t.Fatalf("expected migrated statistics: %q, %v", stats, err)
		}
		return
	}
	schemaCheck, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-Atc", `
SELECT to_regclass('agentapi_kv') IS NULL AND to_regclass('agentapi_records') IS NULL
AND to_regclass('agentapi_kv_unclassified') IS NULL
AND NOT EXISTS (
  SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace
  AND relname LIKE 'agentapi_%' AND (relispartition OR relkind = 'p')
)`)
	if err != nil || schemaCheck != "t" {
		t.Fatalf("expected standalone resource tables and removal of the legacy parent: %q, %v", schemaCheck, err)
	}
	legacy, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-Atc", `
SELECT resource || ':' || version || ':' || owner_scope || ':' || encode(value, 'hex')
FROM (
  SELECT tableoid::regclass AS resource, key, version, owner_scope, value, updated_at, namespace FROM agentapi_audit_events
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_webhook_deliveries
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_esm_commands
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_github_broker_leases
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_sandbox_domains
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_session_context_templates
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_secrets
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_settings
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_session_ttl_deletions
  UNION ALL SELECT tableoid::regclass, key, version, owner_scope, value, updated_at, namespace FROM agentapi_config_maps
) AS resources
WHERE namespace = 'legacy' AND updated_at = '2026-01-01T00:00:00Z' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	wantLegacy := strings.Join([]string{
		"agentapi_session_context_templates:11:workspace-owner:abcd",
		"agentapi_audit_events:3::aa",
		"agentapi_webhook_deliveries:4::bb",
		"agentapi_esm_commands:5::cc",
		"agentapi_github_broker_leases:8::ee",
		"agentapi_sandbox_domains:9::ff",
		"agentapi_settings:7:legacy-owner:deadbeef",
		"agentapi_session_ttl_deletions:6::dd",
		"agentapi_config_maps:2::beef",
	}, "\n")
	if legacy != wantLegacy {
		t.Fatalf("unexpected legacy rows after migration: %q", legacy)
	}

	// The fixture is tiny. Disable sequential scans to verify that both
	// predicates are eligible as index conditions regardless of table size.
	plan, err := kube(t.Context(), "", "exec", name+"-postgres", "--", "psql", "-U", "ccplant", "-d", "ccplant", "-Atc", `
SET enable_seqscan = off;
EXPLAIN (COSTS OFF) SELECT key, version, metadata, owner_scope, value
FROM agentapi_github_broker_leases
WHERE namespace = 'legacy' AND (metadata -> 'labels' ->> 'agentapi.ccplant.io/session-id-hash') = 'abcd'`)
	if err != nil || !strings.Contains(plan, "agentapi_github_broker_leases_session_hash_idx") ||
		!strings.Contains(plan, "Index Cond:") || strings.Contains(plan, "Filter:") {
		t.Fatalf("expected the session hash index to cover both predicates: %q, %v", plan, err)
	}
}

func createEncryptedLibSQLFixture(t *testing.T, path string) {
	t.Helper()
	writeEncryptedLibSQLFixture(t, path, "e2e", "e2e-settings", false)
}

func writeEncryptedLibSQLFixture(t *testing.T, path, namespace, key string, dedicated bool) {
	t.Helper()
	labels := map[string]string{"agentapi.proxy/settings": "true"}
	plaintext, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"name": key, "namespace": namespace, "labels": labels},
		"data":     map[string]string{"value": "cG9zdGdyZXMtcm91bmR0cmlw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	kek := make([]byte, 32)
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		t.Fatal(err)
	}
	wrapped := sealE2E(t, kek, dek, []byte("agentapi-kv-dek/v1\x00secret\x00"+namespace+"\x00"+key), true)
	aad, err := json.Marshal(struct {
		Format    string            `json:"format"`
		Kind      string            `json:"kind"`
		Namespace string            `json:"namespace"`
		Key       string            `json:"key"`
		Labels    map[string]string `json:"labels"`
	}{"agentapi-kv-envelope/v1", "secret", namespace, key, labels})
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, nonce := sealE2EValue(t, dek, plaintext, aad)
	envelope, err := json.Marshal(map[string]string{
		"format": "agentapi-kv-envelope/v1", "key_id": "source",
		"wrapped_dek": base64.StdEncoding.EncodeToString(wrapped),
		"nonce":       base64.StdEncoding.EncodeToString(nonce),
		"ciphertext":  base64.StdEncoding.EncodeToString(ciphertext),
	})
	if err != nil {
		t.Fatal(err)
	}
	metadata, _ := json.Marshal(map[string]any{"format": "agentapi-kv-metadata/v1", "labels": labels})
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if dedicated {
		_, err := db.Exec(`CREATE TABLE agentapi_settings (
namespace TEXT NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL,
value BLOB NOT NULL, updated_at TEXT NOT NULL, owner_scope TEXT NOT NULL,
metadata TEXT NOT NULL, PRIMARY KEY(namespace, key));
INSERT INTO agentapi_settings VALUES (?, ?, 17, ?, ?, '', ?)`, namespace, key, envelope, time.Now().UTC().Format(time.RFC3339Nano), metadata)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	_, err = db.Exec(`CREATE TABLE agentapi_kv (
kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL,
value BLOB NOT NULL, updated_at TEXT NOT NULL, owner_scope TEXT NOT NULL DEFAULT '',
metadata TEXT NOT NULL, PRIMARY KEY(kind, namespace, key));
INSERT INTO agentapi_kv(kind, namespace, key, version, value, updated_at, owner_scope, metadata)
VALUES (?, ?, ?, 1, ?, ?, '', ?)`, "secret", namespace, key, envelope, time.Now().UTC().Format(time.RFC3339Nano), metadata)
	if err != nil {
		t.Fatal(err)
	}
}

func sealE2E(t *testing.T, key, plaintext, aad []byte, prefixNonce bool) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	sealed := aead.Seal(nil, nonce, plaintext, aad)
	if prefixNonce {
		return append(nonce, sealed...)
	}
	return sealed
}

func sealE2EValue(t *testing.T, key, plaintext, aad []byte) ([]byte, []byte) {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	return aead.Seal(nil, nonce, plaintext, aad), nonce
}

func createStatisticsMigrationFixture(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`CREATE TABLE agentapi_usage_events (
event_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, agent_session_id TEXT,
turn_id TEXT, response_id TEXT, user_id TEXT NOT NULL, scope TEXT NOT NULL,
team_id TEXT, agent_type TEXT NOT NULL, provider TEXT, model TEXT NOT NULL,
input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
cached_input_tokens INTEGER NOT NULL DEFAULT 0, cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
reasoning_tokens INTEGER NOT NULL DEFAULT 0, occurred_at TEXT NOT NULL, received_at TEXT NOT NULL);
INSERT INTO agentapi_usage_events (event_id,session_id,user_id,scope,agent_type,model,input_tokens,occurred_at,received_at)
VALUES ('usage-1','session','principal','user','codex','model',4294967296,'2026-01-01T00:00:00Z','2026-01-01T00:00:01Z');
CREATE TABLE agentapi_session_count_dimensions (pool TEXT NOT NULL, principal_id TEXT NOT NULL, PRIMARY KEY(pool, principal_id));
INSERT INTO agentapi_session_count_dimensions VALUES ('pool','principal');
CREATE TABLE agentapi_session_status_events (
event_id TEXT PRIMARY KEY, occurred_at TEXT NOT NULL, session_id TEXT NOT NULL, pool TEXT NOT NULL,
scope TEXT NOT NULL, principal_id TEXT NOT NULL, status TEXT NOT NULL);
INSERT INTO agentapi_session_status_events VALUES ('status-1','2026-01-01T00:00:00Z','session','pool','user','principal','running');`)
	if err != nil {
		t.Fatal(err)
	}
}
