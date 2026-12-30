package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKVStoreMigrateResolvesSecondaryEnvironmentAtRuntime(t *testing.T) {
	t.Setenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID", "primary")
	t.Setenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS", `{"primary":"alias/ccplant-encryption-dev"}`)
	t.Setenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_PROVIDER", "aws-kms-branch-scoped")
	t.Setenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KMS_REGION", "ap-northeast-1")

	command := newKVStoreMigrateCommand()
	resolveKVStoreEnvironment(command)
	tests := map[string]string{
		"encryption-active-key-id": "primary",
		"encryption-keys-json":     `{"primary":"alias/ccplant-encryption-dev"}`,
		"encryption-provider":      "aws-kms-branch-scoped",
		"encryption-kms-region":    "ap-northeast-1",
	}
	for name, want := range tests {
		got, err := command.Flags().GetString(name)
		if err != nil {
			t.Fatalf("get %s flag: %v", name, err)
		}
		if got != want {
			t.Errorf("%s default = %q, want %q", name, got, want)
		}
	}
}

func TestCollectApplicationKVRecordsIncludesAllAgentAPIOwnedResources(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "test", Labels: map[string]string{"agentapi.proxy/settings": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "logical-pool", Namespace: "test", Labels: map[string]string{"agentapi.proxy/session-runner-resource": "logical-pool"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "subscriptions", Namespace: "test", Labels: map[string]string{"app.kubernetes.io/component": "notification-subscription", "agentapi.proxy/user-id": "user"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "future-secret", Namespace: "test", Labels: map[string]string{"agentapi.proxy/future-resource": "v1"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-connection", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/github-connection": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-identity", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/github-identity": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-principal", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/github-principal": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-oauth-state", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/github-oauth-state": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-broker-lease", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/github-broker-lease": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "google-connection", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/google-connection": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "google-identity", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/google-identity": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "google-oauth-state", Namespace: "test", Labels: map[string]string{"agentapi.ccplant.io/google-oauth-state": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "helm-release", Namespace: "test", Labels: map[string]string{"owner": "helm"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sandbox-domains", Namespace: "test", Labels: map[string]string{"agentapi.proxy/type": "sandbox-domains"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-shares", Namespace: "test"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "future-config", Namespace: "test", Labels: map[string]string{"agentapi.proxy/future-resource": "v1"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-kv-replication-lock-test", Namespace: "test", Labels: map[string]string{"internal.ccplant.io/kv-replication-lock": "true"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "server-config", Namespace: "test", Labels: map[string]string{"app.kubernetes.io/name": "agentapi-proxy"}}},
	)

	records, err := collectApplicationKVRecords(context.Background(), client, "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 12 {
		t.Fatalf("got %d records, want 12: %#v", len(records), records)
	}
	got := make(map[string]bool, len(records))
	for _, record := range records {
		got[string(record.Kind)+"/"+record.Key] = true
	}
	for _, identity := range []string{
		"configmap/agentapi-session-shares", "configmap/future-config", "configmap/sandbox-domains",
		"secret/future-secret", "secret/github-connection", "secret/github-identity", "secret/github-principal",
		"secret/google-connection", "secret/google-identity",
		"secret/logical-pool", "secret/settings", "secret/subscriptions",
	} {
		if !got[identity] {
			t.Errorf("missing application record %s: %#v", identity, records)
		}
	}
	for _, identity := range []string{
		"secret/github-broker-lease", "secret/github-oauth-state", "secret/google-oauth-state", "secret/helm-release",
		"configmap/agentapi-kv-replication-lock-test", "configmap/server-config",
	} {
		if got[identity] {
			t.Errorf("included non-application record %s", identity)
		}
	}
}

func TestMigrateKubernetesKVIsIdempotent(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "test", Labels: map[string]string{"agentapi.proxy/settings": "true"}}, Data: map[string][]byte{"settings.json": []byte(`{"name":"user"}`)}},
	)
	store := newMemoryKVStore()
	options := kvStoreMigrateOptions{namespace: "test"}

	first, err := migrateKubernetesKV(context.Background(), client, store, options)
	if err != nil {
		t.Fatal(err)
	}
	if first.Copied != 1 || first.Skipped != 0 {
		t.Fatalf("unexpected first result: %#v", first)
	}
	second, err := migrateKubernetesKV(context.Background(), client, store, options)
	if err != nil {
		t.Fatal(err)
	}
	if second.Copied != 0 || second.Skipped != 1 {
		t.Fatalf("unexpected second result: %#v", second)
	}
}

func TestMigrateKubernetesKVConflictAndOverwrite(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sandbox-domains", Namespace: "test", Labels: map[string]string{"agentapi.proxy/type": "sandbox-domains"}}, Data: map[string]string{"sandbox-domains.json": "source"}},
	)
	store := newMemoryKVStore()
	_, err := store.Create(context.Background(), kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "test", Key: "sandbox-domains", Value: []byte("destination")})
	if err != nil {
		t.Fatal(err)
	}

	result, err := migrateKubernetesKV(context.Background(), client, store, kvStoreMigrateOptions{namespace: "test"})
	if err == nil || result.Conflicts != 1 {
		t.Fatalf("expected one conflict, got result=%#v err=%v", result, err)
	}
	result, err = migrateKubernetesKV(context.Background(), client, store, kvStoreMigrateOptions{namespace: "test", overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 1 {
		t.Fatalf("expected one update, got %#v", result)
	}
}

func TestMigrateKubernetesKVDryRunDoesNotWrite(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-schedules", Namespace: "test"}},
	)
	store := newMemoryKVStore()
	result, err := migrateKubernetesKV(context.Background(), client, store, kvStoreMigrateOptions{namespace: "test", dryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 || result.Entries[0].Status != "would-copy" {
		t.Fatalf("unexpected dry-run result: %#v", result)
	}
	if _, err := store.Get(context.Background(), kvstore.KindSecret, "test", "agentapi-schedules"); !errors.Is(err, kvstore.ErrNotFound) {
		t.Fatalf("dry-run wrote a record: %v", err)
	}
}

func TestMigrateKubernetesKVToLocalLibSQLFile(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "test", Labels: map[string]string{"agentapi.proxy/settings": "true"}}, Data: map[string][]byte{"settings.json": []byte(`{"name":"local-e2e"}`)}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sandbox-domains", Namespace: "test", Labels: map[string]string{"agentapi.proxy/type": "sandbox-domains"}}, Data: map[string]string{"sandbox-domains.json": `{"title":"migrate me"}`}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "notification-subscriptions-user", Namespace: "test", Labels: map[string]string{"app.kubernetes.io/component": "notification-subscription"}}},
	)
	databaseURL := "file://" + filepath.Join(t.TempDir(), "migration.db")
	store, err := kvstore.NewLibSQLStore(ctx, databaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	result, err := migrateKubernetesKV(ctx, client, store, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Selected != 2 || result.Copied != 2 {
		t.Fatalf("unexpected migration result: %#v", result)
	}
	for _, identity := range []struct {
		kind kvstore.Kind
		key  string
	}{{kvstore.KindSecret, "settings"}, {kvstore.KindConfigMap, "sandbox-domains"}} {
		if _, err := store.Get(ctx, identity.kind, "test", identity.key); err != nil {
			t.Fatalf("read migrated %s/%s: %v", identity.kind, identity.key, err)
		}
	}
	if _, err := store.Get(ctx, kvstore.KindSecret, "test", "notification-subscriptions-user"); !errors.Is(err, kvstore.ErrNotFound) {
		t.Fatalf("non-AgentAPI-owned Secret was migrated: %v", err)
	}
	second, err := migrateKubernetesKV(ctx, client, store, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Skipped != 2 {
		t.Fatalf("expected idempotent skips, got %#v", second)
	}
}

func TestMigrateKubernetesKVEncryptsEveryDedicatedResourceTable(t *testing.T) {
	ctx := context.Background()
	resources := []struct {
		table, name, labelKey, labelValue string
		kind                              kvstore.Kind
	}{
		{"agentapi_settings", "settings", "agentapi.proxy/settings", "true", kvstore.KindSecret},
		{"agentapi_credentials", "credentials", "agentapi.proxy/credentials", "true", kvstore.KindSecret},
		{"agentapi_shares", "shares", "agentapi.proxy/shares", "true", kvstore.KindConfigMap},
		{"agentapi_team_configs", "team-config", "agentapi.proxy/team-config", "true", kvstore.KindSecret},
		{"agentapi_personal_api_keys", "personal-api-key", "agentapi.proxy/personal-api-key", "true", kvstore.KindSecret},
		{"agentapi_api_tokens", "api-token", "agentapi.proxy/api-token", "true", kvstore.KindSecret},
		{"agentapi_local_users", "local-user", "agentapi.proxy/local-user", "true", kvstore.KindSecret},
		{"agentapi_sandbox_policies", "sandbox-policy", "agentapi.proxy/type", "sandbox-policy", kvstore.KindConfigMap},
		{"agentapi_sandbox_domains", "sandbox-domains", "agentapi.proxy/type", "sandbox-domains", kvstore.KindConfigMap},
		{"agentapi_session_routes", "session-route", "agentapi.proxy/session-route", "true", kvstore.KindSecret},
		{"agentapi_user_files", "user-files", "agentapi.proxy/user-files", "true", kvstore.KindSecret},
		{"agentapi_session_profiles", "session-profile", "agentapi.proxy/session-profile", "true", kvstore.KindSecret},
		{"agentapi_slackbots", "slackbot", "agentapi.proxy/slackbot", "true", kvstore.KindSecret},
		{"agentapi_webhooks", "webhook", "agentapi.proxy/webhook", "true", kvstore.KindSecret},
		{"agentapi_user_team_mappings", "user-team-mapping", "agentapi.proxy/type", "user-team-mapping", kvstore.KindConfigMap},
		{"agentapi_codex_auth_attempts", "codex-auth", "agentapi.proxy/codex-device-auth-attempt", "true", kvstore.KindSecret},
		{"agentapi_codex_auth_locks", "codex-auth-lock", "agentapi.proxy/codex-device-auth-attempt", "lock", kvstore.KindSecret},
		{"agentapi_schedules", "schedule", "agentapi.proxy/schedule", "true", kvstore.KindSecret},
		{"agentapi_system_settings", "agentapi-admin-system-settings-test", "agentapi.proxy/system-settings", "true", kvstore.KindSecret},
	}
	client := fake.NewSimpleClientset()
	for _, resource := range resources {
		metadata := metav1.ObjectMeta{Name: resource.name, Namespace: "source", Labels: map[string]string{resource.labelKey: resource.labelValue}}
		var createErr error
		if resource.kind == kvstore.KindConfigMap {
			_, createErr = client.CoreV1().ConfigMaps("source").Create(ctx, &corev1.ConfigMap{ObjectMeta: metadata, Data: map[string]string{"payload": "plaintext-" + resource.table}}, metav1.CreateOptions{})
		} else {
			_, createErr = client.CoreV1().Secrets("source").Create(ctx, &corev1.Secret{ObjectMeta: metadata, Data: map[string][]byte{"payload": []byte("plaintext-" + resource.table)}}, metav1.CreateOptions{})
		}
		if createErr != nil {
			t.Fatal(createErr)
		}
	}

	databasePath := filepath.Join(t.TempDir(), "encrypted-migration.db")
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+databasePath, "")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := encryptedMigrationDestination(ctx, backend, true, "local", "migration-key", "", `{"migration-key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`, defaultMigrationBranchCacheMaxEntries)
	if err != nil {
		t.Fatal(err)
	}
	result, err := migrateKubernetesKV(ctx, client, destination, kvStoreMigrateOptions{namespace: "source", destinationNamespace: "destination"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Selected != len(resources) || result.Copied != len(resources) {
		t.Fatalf("migration result = %#v, want %d encrypted copies", result, len(resources))
	}

	for _, resource := range resources {
		got, err := destination.Get(ctx, resource.kind, "destination", resource.name)
		if err != nil {
			t.Fatalf("decrypt migrated %s: %v", resource.table, err)
		}
		var payload string
		if resource.kind == kvstore.KindConfigMap {
			var configMap corev1.ConfigMap
			if err := json.Unmarshal(got.Value, &configMap); err != nil {
				t.Fatal(err)
			}
			payload = configMap.Data["payload"]
		} else {
			var secret corev1.Secret
			if err := json.Unmarshal(got.Value, &secret); err != nil {
				t.Fatal(err)
			}
			payload = string(secret.Data["payload"])
		}
		if payload != "plaintext-"+resource.table {
			t.Fatalf("%s decrypted payload = %q", resource.table, payload)
		}
	}
	if err := destination.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, resource := range resources {
		var raw []byte
		query := "SELECT value FROM " + resource.table + " WHERE namespace = ? AND key = ?"
		if err := db.QueryRowContext(ctx, query, "destination", resource.name).Scan(&raw); err != nil {
			t.Fatalf("read raw %s value: %v", resource.table, err)
		}
		var envelope struct {
			Format string `json:"format"`
			KeyID  string `json:"key_id"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("%s stored plaintext/non-envelope value: %v", resource.table, err)
		}
		if envelope.Format != "agentapi-kv-envelope/v1" || envelope.KeyID != "migration-key" {
			t.Fatalf("%s envelope = %#v", resource.table, envelope)
		}
	}
	var fallbackCount int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM agentapi_extension_records WHERE namespace = ?", "destination").Scan(&fallbackCount); err != nil {
		t.Fatal(err)
	}
	if fallbackCount != 0 {
		t.Fatalf("fallback contains %d migrated dedicated resources", fallbackCount)
	}
}

func TestEncryptedMigrationDestinationRejectsUnsupportedProvider(t *testing.T) {
	store := newMemoryKVStore()
	_, err := encryptedMigrationDestination(context.Background(), store, true, "unknown-kms", "active", "", `{"active":"key-ref"}`, defaultMigrationBranchCacheMaxEntries)
	if err == nil || !strings.Contains(err.Error(), "unsupported KV encryption provider") {
		t.Fatalf("expected unsupported provider error, got %v", err)
	}
}

func TestEncryptedMigrationDestinationRequiresKeysForEncryptedBackend(t *testing.T) {
	store := newMemoryKVStore()
	_, err := encryptedMigrationDestination(context.Background(), store, true, "", "", "", "", defaultMigrationBranchCacheMaxEntries)
	if err == nil || !strings.Contains(err.Error(), "encrypted backend requires") {
		t.Fatalf("expected missing encryption configuration error, got %v", err)
	}
	plain, err := encryptedMigrationDestination(context.Background(), store, false, "", "", "", "", defaultMigrationBranchCacheMaxEntries)
	if err != nil || plain != store {
		t.Fatalf("plain destination = %#v, err=%v", plain, err)
	}
}

func TestBuildMigrationStoreAcceptsEncryptedLibSQLBackend(t *testing.T) {
	store, err := buildMigrationStore(context.Background(), migrationStoreConfig{
		backend: "libsql-encrypted", databaseURL: "file://" + filepath.Join(t.TempDir(), "encrypted.db"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
}

func TestEncryptedSQLMigrationDecryptsSourceAndReencryptsDestination(t *testing.T) {
	ctx := context.Background()
	sourceBackend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "source.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	source, err := encryptedMigrationDestination(ctx, sourceBackend, true, "local", "source-key", "", `{"source-key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`, defaultMigrationBranchCacheMaxEntries)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	destinationBackend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "destination.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := encryptedMigrationDestination(ctx, destinationBackend, true, "local", "destination-key", "", `{"destination-key":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}`, defaultMigrationBranchCacheMaxEntries)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = destination.Close() }()

	value := []byte(`{"metadata":{"name":"settings","namespace":"test","labels":{"agentapi.proxy/settings":"true"}},"data":{"token":"c2VjcmV0"}}`)
	if _, err := source.Create(ctx, kvstore.Record{Kind: kvstore.KindSecret, Namespace: "test", Key: "settings", Value: value}); err != nil {
		t.Fatal(err)
	}
	result, err := migrateKVStores(ctx, source, destination, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 {
		t.Fatalf("result = %#v", result)
	}
	got, err := destination.Get(ctx, kvstore.KindSecret, "test", "settings")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Value, value) {
		t.Fatalf("migrated plaintext = %q, want %q", got.Value, value)
	}
}

func TestBackendRequiresEncryption(t *testing.T) {
	for _, backend := range []string{"libsql-encrypted", "postgres-encrypted"} {
		if !backendRequiresEncryption(backend) {
			t.Fatalf("%s should require encryption", backend)
		}
	}
	for _, backend := range []string{"kubernetes", "libsql", "postgres"} {
		if backendRequiresEncryption(backend) {
			t.Fatalf("%s unexpectedly marked encrypted", backend)
		}
	}
}

func TestMigrateConfiguredStorePair(t *testing.T) {
	ctx := context.Background()
	source, destination := newMemoryKVStore(), newMemoryKVStore()
	value := []byte(`{"metadata":{"name":"sandbox-domains","namespace":"test","labels":{"agentapi.proxy/type":"sandbox-domains"}},"data":{"sandbox-domains.json":"source"}}`)
	if _, err := source.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "test", Key: "sandbox-domains", Value: value}); err != nil {
		t.Fatal(err)
	}
	result, err := migrateKVStores(ctx, source, destination, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 {
		t.Fatalf("result = %#v", result)
	}
	got, err := destination.Get(ctx, kvstore.KindConfigMap, "test", "sandbox-domains")
	if err != nil || string(got.Value) != string(value) {
		t.Fatalf("destination record = %#v, err=%v", got, err)
	}
}

func TestOnlineMigrationDoesNotRecreateRecordDeletedAfterScan(t *testing.T) {
	ctx := context.Background()
	backend := newMemoryKVStore()
	value := []byte(`{"metadata":{"name":"sandbox-domains","namespace":"test","labels":{"agentapi.proxy/type":"sandbox-domains"}},"data":{"sandbox-domains.json":"source"}}`)
	created, err := backend.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "test", Key: "sandbox-domains", Value: value})
	if err != nil {
		t.Fatal(err)
	}
	source := &deleteAfterScanStore{memoryKVStore: backend, delete: created}
	destination := newMemoryKVStore()

	result, err := migrateKVStores(ctx, source, destination, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped != 1 || len(result.Entries) != 1 || result.Entries[0].Status != "source-deleted" {
		t.Fatalf("result = %#v", result)
	}
	if _, err := destination.Get(ctx, created.Kind, created.Namespace, created.Key); !errors.Is(err, kvstore.ErrNotFound) {
		t.Fatalf("deleted source was recreated in destination: %v", err)
	}
}

func TestMigrateConfiguredStorePairCanonicalizesStaleLabels(t *testing.T) {
	ctx := context.Background()
	source, backend := newMemoryKVStore(), newMemoryKVStore()
	value := []byte(`{"metadata":{"name":"pool","namespace":"test","labels":{"agentapi.proxy/session-runner-resource":"logical-pool"}},"data":{}}`)
	if _, err := source.Create(ctx, kvstore.Record{
		Kind: kvstore.KindSecret, Namespace: "test", Key: "pool", Value: value,
		Labels: map[string]string{"agentapi.proxy/session-runner-resource": "stale"},
	}); err != nil {
		t.Fatal(err)
	}
	keyring, err := kvstore.NewLocalKeyring("active", map[string]string{
		"active": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	})
	if err != nil {
		t.Fatal(err)
	}
	destination, err := kvstore.NewEncryptedStore(backend, keyring)
	if err != nil {
		t.Fatal(err)
	}
	result, err := migrateKVStores(ctx, source, destination, kvStoreMigrateOptions{namespace: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 {
		t.Fatalf("result = %#v", result)
	}
	got, err := destination.Get(ctx, kvstore.KindSecret, "test", "pool")
	if err != nil {
		t.Fatal(err)
	}
	if got.Labels["agentapi.proxy/session-runner-resource"] != "logical-pool" {
		t.Fatalf("labels = %#v", got.Labels)
	}
}

func TestMigrateConfiguredStorePairRewritesDestinationNamespace(t *testing.T) {
	ctx := context.Background()
	source, destination := newMemoryKVStore(), newMemoryKVStore()
	value := []byte(`{"metadata":{"name":"sandbox-domains","namespace":"logical","labels":{"agentapi.proxy/type":"sandbox-domains"}},"data":{"sandbox-domains.json":"source"}}`)
	if _, err := source.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "logical", Key: "sandbox-domains", Value: value}); err != nil {
		t.Fatal(err)
	}
	result, err := migrateKVStores(ctx, source, destination, kvStoreMigrateOptions{namespace: "logical", destinationNamespace: "runtime"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 || result.Entries[0].Namespace != "runtime" {
		t.Fatalf("result = %#v", result)
	}
	if _, err := destination.Get(ctx, kvstore.KindConfigMap, "runtime", "sandbox-domains"); err != nil {
		t.Fatalf("destination record: %v", err)
	}
	if _, err := destination.Get(ctx, kvstore.KindConfigMap, "logical", "sandbox-domains"); !errors.Is(err, kvstore.ErrNotFound) {
		t.Fatalf("logical namespace record err=%v, want not found", err)
	}
}

func TestMigrationStoreConfigsUseReplicatedEnvironment(t *testing.T) {
	options := kvStoreMigrateOptions{
		primaryBackend:       "kubernetes",
		secondaryBackend:     "libsql",
		secondaryDatabaseURL: "http://libsql:8080",
		secondaryAuthToken:   "token",
	}
	primary, secondary, err := options.storeConfigs()
	if err != nil {
		t.Fatal(err)
	}
	if primary.backend != "kubernetes" || secondary.backend != "libsql" || secondary.databaseURL != "http://libsql:8080" || secondary.authToken != "token" {
		t.Fatalf("primary=%#v secondary=%#v", primary, secondary)
	}
}

func TestMigrationStoreConfigsPreserveLegacyFlags(t *testing.T) {
	primary, secondary, err := (kvStoreMigrateOptions{legacyDatabaseURL: "file:///tmp/legacy.db", legacyAuthToken: "token"}).storeConfigs()
	if err != nil {
		t.Fatal(err)
	}
	if primary.backend != "kubernetes" || secondary.backend != "libsql" || secondary.databaseURL != "file:///tmp/legacy.db" {
		t.Fatalf("primary=%#v secondary=%#v", primary, secondary)
	}
}

type memoryKVStore struct {
	mu      sync.Mutex
	records map[string]kvstore.Record
}

type deleteAfterScanStore struct {
	*memoryKVStore
	delete kvstore.Record
	done   bool
}

func (s *deleteAfterScanStore) Scan(ctx context.Context, query kvstore.ScanQuery) ([]kvstore.Record, error) {
	records, err := s.memoryKVStore.Scan(ctx, query)
	if err == nil && !s.done && query.Kind == s.delete.Kind {
		s.done = true
		_ = s.Delete(ctx, s.delete.Kind, s.delete.Namespace, s.delete.Key, s.delete.Version)
	}
	return records, err
}

func newMemoryKVStore() *memoryKVStore { return &memoryKVStore{records: map[string]kvstore.Record{}} }
func (s *memoryKVStore) Close() error  { return nil }

func memoryKVKey(kind kvstore.Kind, namespace, key string) string {
	return string(kind) + "/" + namespace + "/" + key
}

func (s *memoryKVStore) Create(_ context.Context, record kvstore.Record) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := memoryKVKey(record.Kind, record.Namespace, record.Key)
	if _, ok := s.records[key]; ok {
		return kvstore.Record{}, kvstore.ErrConflict
	}
	record.Version = 1
	s.records[key] = record
	return record, nil
}

func (s *memoryKVStore) Update(_ context.Context, record kvstore.Record) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := memoryKVKey(record.Kind, record.Namespace, record.Key)
	existing, ok := s.records[key]
	if !ok || existing.Version != record.Version {
		return kvstore.Record{}, kvstore.ErrConflict
	}
	record.Version++
	s.records[key] = record
	return record, nil
}

func (s *memoryKVStore) Get(_ context.Context, kind kvstore.Kind, namespace, key string) (kvstore.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[memoryKVKey(kind, namespace, key)]
	if !ok {
		return kvstore.Record{}, kvstore.ErrNotFound
	}
	return record, nil
}

func (s *memoryKVStore) Delete(_ context.Context, kind kvstore.Kind, namespace, key string, version int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mapKey := memoryKVKey(kind, namespace, key)
	record, ok := s.records[mapKey]
	if !ok {
		return kvstore.ErrNotFound
	}
	if record.Version != version {
		return kvstore.ErrConflict
	}
	delete(s.records, mapKey)
	return nil
}

func (s *memoryKVStore) List(_ context.Context, query kvstore.Query) ([]kvstore.Record, error) {
	return s.recordsFor(query.Kind, query.Namespace), nil
}

func (s *memoryKVStore) Scan(_ context.Context, query kvstore.ScanQuery) ([]kvstore.Record, error) {
	return s.recordsFor(query.Kind, query.Namespace), nil
}

func (s *memoryKVStore) recordsFor(kind kvstore.Kind, namespace string) []kvstore.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var records []kvstore.Record
	for _, record := range s.records {
		if record.Kind == kind && record.Namespace == namespace {
			records = append(records, record)
		}
	}
	return records
}

func TestReconcileKVStoresRepairsOnlyExplicitlyAllowedDifferences(t *testing.T) {
	ctx := t.Context()
	source, destination := newMemoryKVStore(), newMemoryKVStore()
	create := func(store kvstore.Store, name, data string, managed bool) {
		t.Helper()
		labels := map[string]string{}
		if managed {
			labels["agentapi.proxy/type"] = "test"
		}
		value, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "test", "labels": labels},
			"data":     map[string]string{"value": data},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "test", Key: name, Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	create(source, "missing", "source", true)
	create(source, "different", "new", true)
	create(source, "same", "original", true)
	create(destination, "different", "old", true)
	create(destination, "same", "original", true)
	create(destination, "extraneous", "old", true)
	create(destination, "operational", "keep", false)

	options := kvStoreMigrateOptions{namespace: "test", reconcile: true, dryRun: true, overwrite: true, deleteExtraneous: true}
	result, err := migrateKVStores(ctx, source, destination, options)
	if err != nil || result.Copied != 1 || result.Updated != 1 || result.Deleted != 1 || result.Skipped != 1 {
		t.Fatalf("dry run = %+v, err=%v", result, err)
	}
	if _, err := destination.Get(ctx, kvstore.KindConfigMap, "test", "missing"); !errors.Is(err, kvstore.ErrNotFound) {
		t.Fatalf("dry run copied a record: %v", err)
	}
	options.dryRun, options.overwrite, options.deleteExtraneous = false, false, false
	result, err = migrateKVStores(ctx, source, destination, options)
	if err == nil || result.Copied != 1 || result.Conflicts != 1 || result.Extraneous != 1 || result.Deleted != 0 {
		t.Fatalf("repair without destructive flags = %+v, err=%v", result, err)
	}
	options.overwrite, options.deleteExtraneous = true, true
	result, err = migrateKVStores(ctx, source, destination, options)
	if err != nil || result.Copied != 0 || result.Updated != 1 || result.Deleted != 1 || result.Skipped != 2 {
		t.Fatalf("repair = %+v, err=%v", result, err)
	}
	if _, err := destination.Get(ctx, kvstore.KindConfigMap, "test", "operational"); err != nil {
		t.Fatalf("untargeted record was removed: %v", err)
	}
	result, err = migrateKVStores(ctx, source, destination, options)
	if err != nil || result.Copied+result.Updated+result.Deleted != 0 {
		t.Fatalf("second repair = %+v, err=%v", result, err)
	}
}

type migrationOverlapDestination struct {
	*memoryKVStore
	workerWriting    chan struct{}
	resumeWorker     chan struct{}
	migrationWaiting chan struct{}
}

func (s *migrationOverlapDestination) Update(ctx context.Context, record kvstore.Record) (kvstore.Record, error) {
	close(s.workerWriting)
	select {
	case <-s.resumeWorker:
		return s.memoryKVStore.Update(ctx, record)
	case <-ctx.Done():
		return kvstore.Record{}, ctx.Err()
	}
}

func (s *migrationOverlapDestination) Create(ctx context.Context, record kvstore.Record) (kvstore.Record, error) {
	created, err := s.memoryKVStore.Create(ctx, record)
	if kvstore.IsReplicationRecordLock(record) && errors.Is(err, kvstore.ErrConflict) {
		select {
		case s.migrationWaiting <- struct{}{}:
		default:
		}
	}
	return created, err
}

func TestMigrationAndBestEffortWorkerConvergeAfterDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		primary := newMemoryKVStore()
		secondary := &migrationOverlapDestination{
			memoryKVStore: newMemoryKVStore(), workerWriting: make(chan struct{}),
			resumeWorker: make(chan struct{}), migrationWaiting: make(chan struct{}, 1),
		}
		store, err := kvstore.NewReplicatedStore(primary, secondary, kvstore.ReplicationModeBestEffort)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		initial, err := store.Create(ctx, kvstore.Record{
			Kind: kvstore.KindConfigMap, Namespace: "test", Key: "sandbox-domains",
			Value: []byte(`{"metadata":{"name":"sandbox-domains","labels":{"agentapi.proxy/type":"sandbox-domains"}},"data":{"value":"initial"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		initial.Value = []byte(`{"metadata":{"name":"sandbox-domains","labels":{"agentapi.proxy/type":"sandbox-domains"}},"data":{"value":"updated"}}`)
		updated, err := store.Update(ctx, initial)
		if err != nil {
			t.Fatal(err)
		}
		<-secondary.workerWriting

		done := make(chan error, 1)
		go func() {
			result, err := migrateKVStores(ctx, primary, secondary, kvStoreMigrateOptions{namespace: "test", overwrite: true})
			if err == nil && (len(result.Entries) != 1 || result.Entries[0].Status != "source-deleted") {
				err = errors.New("migrate did not re-read the deleted record under the destination lock")
			}
			done <- err
		}()
		<-secondary.migrationWaiting
		if err := store.Delete(ctx, updated.Kind, updated.Namespace, updated.Key, updated.Version); err != nil {
			t.Fatal(err)
		}
		close(secondary.resumeWorker)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := secondary.Get(ctx, updated.Kind, updated.Namespace, updated.Key); !errors.Is(err, kvstore.ErrNotFound) {
			t.Fatalf("secondary contains deleted record: %v", err)
		}
	})
}
