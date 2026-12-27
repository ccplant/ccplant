package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCollectNamedSecretRecordsSelectsOnlyExplicitNames(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-worker-slack-default", Namespace: "application"}, Data: map[string][]byte{"bot-token": []byte("secret")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "unselected", Namespace: "application"}},
	)
	records, err := collectNamedSecretRecords(context.Background(), kvstore.NewKubernetesStore(client), "application", []string{"agentapi-worker-slack-default", "agentapi-worker-slack-default"})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Key != "agentapi-worker-slack-default" || records[0].Kind != kvstore.KindSecret {
		t.Fatalf("records = %#v", records)
	}
}

func TestBackfillSecretDestinationUsesPrimaryStoreEnvironment(t *testing.T) {
	values := map[string]string{
		"AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL":             "libsql://primary.example",
		"AGENTAPI_KV_STORE_PRIMARY_AUTH_TOKEN":               "primary-auth",
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID": "primary-key",
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS":          `{"primary-key":"key-ref"}`,
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_PROVIDER":      "cloud-kms-branch-scoped",
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KMS_REGION":    "ap-northeast-1",
	}
	for name, value := range values {
		t.Setenv(name, value)
	}
	config := resolveBackfillSecretDestination(newKVStoreBackfillSecretCommand(), backfillSecretStoreConfig{})
	got := []string{config.databaseURL, config.authToken, config.activeKeyID, config.keysJSON, config.provider, config.kmsRegion}
	want := []string{"libsql://primary.example", "primary-auth", "primary-key", `{"primary-key":"key-ref"}`, "cloud-kms-branch-scoped", "ap-northeast-1"}
	if !slices.Equal(got, want) {
		t.Fatal("backfill environment defaults did not match")
	}
}

func TestBackfillSecretDestinationPrefersSecondaryOverPrimary(t *testing.T) {
	t.Setenv("AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL", "libsql://secondary.example")
	t.Setenv("AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL", "libsql://primary.example")
	command := newKVStoreBackfillSecretCommand()
	config := resolveBackfillSecretDestination(command, backfillSecretStoreConfig{})
	if config.databaseURL != "libsql://secondary.example" {
		t.Fatal("expected the secondary database")
	}
	if err := command.ParseFlags([]string{"--database-url="}); err != nil {
		t.Fatal(err)
	}
	config = resolveBackfillSecretDestination(command, backfillSecretStoreConfig{})
	if config.databaseURL != "" {
		t.Fatal("explicit empty flag must override the environment")
	}
}

func TestCollectNamedSecretRecordsRejectsMissingSecret(t *testing.T) {
	_, err := collectNamedSecretRecords(context.Background(), kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "application", []string{"missing"})
	if err == nil || !strings.Contains(err.Error(), "source Secret application/missing not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestBackfillSecretEncryptsOperationalSecretInLibSQLFallback(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-worker-slack-default", Namespace: "application"},
		Data:       map[string][]byte{"bot-token": []byte("xoxb-test")},
	})
	source := kvstore.NewKubernetesStore(client)
	databasePath := filepath.Join(t.TempDir(), "backfill.db")
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+databasePath, "")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := encryptedMigrationDestination(ctx, backend, true, "local", "active", "", `{"active":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`, defaultMigrationBranchCacheMaxEntries)
	if err != nil {
		t.Fatal(err)
	}
	ctx, scopedSource, destination := bindNamedSecrets(ctx, source, destination, []string{"agentapi-worker-slack-default"}, kvStoreBackfillSecretOptions{namespace: "application"})
	records, err := collectNamedSecretRecords(ctx, scopedSource, "application", []string{"agentapi-worker-slack-default"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := migrateSelectedKVStoreRecords(ctx, scopedSource, destination, records, kvStoreMigrateOptions{namespace: "application"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Copied != 1 {
		t.Fatalf("result = %#v", result)
	}
	got, err := destination.Get(ctx, kvstore.KindSecret, "application", "agentapi-worker-slack-default")
	if err != nil {
		t.Fatal(err)
	}
	var secret corev1.Secret
	if err := json.Unmarshal(got.Value, &secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["bot-token"]) != "xoxb-test" {
		t.Fatalf("decrypted bot token mismatch")
	}
	if err := destination.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM agentapi_worker_settings WHERE namespace = ? AND key = ?`, "application", "agentapi-worker-slack-default").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "xoxb-test") {
		t.Fatal("libSQL stored plaintext token")
	}
	var envelope struct {
		Format string `json:"format"`
		KeyID  string `json:"key_id"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Format != "agentapi-kv-envelope/v1" || envelope.KeyID != "active" {
		t.Fatalf("envelope = %#v", envelope)
	}
}

func TestBackfillSecretRequiresEncryptionConfiguration(t *testing.T) {
	store := newMemoryKVStore()
	_, err := encryptedMigrationDestination(context.Background(), store, true, "", "", "", "", defaultMigrationBranchCacheMaxEntries)
	if err == nil || !strings.Contains(err.Error(), "encrypted backend requires") {
		t.Fatalf("error = %v", err)
	}
}

func TestWorkerBackfillGrant(t *testing.T) {
	const name = "agentapi-worker-slack-default"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	opts := kvStoreBackfillSecretOptions{namespace: "src", destinationNamespace: "dst"}
	ctx, source, destination := bindNamedSecrets(ctx, store, store, []string{name}, opts)
	record := kvstore.Record{Kind: kvstore.KindSecret, Namespace: "dst", Key: name}
	denied := func(_ kvstore.Record, err error) {
		t.Helper()
		if err != kvstore.ErrAccessDenied {
			t.Fatal("expected backfill capability denial")
		}
	}
	denied(source.Get(ctx, kvstore.KindSecret, "src", "agentapi-worker-control"))
	denied(source.Get(ctx, kvstore.KindSecret, "dst", name))
	denied(source.Create(ctx, record))
	denied(destination.Update(ctx, record))
	denied(destination.Get(context.Background(), kvstore.KindSecret, "dst", name))
	if err := destination.Delete(ctx, record.Kind, record.Namespace, name, 1); err != kvstore.ErrAccessDenied {
		t.Fatal("unexpected delete authority")
	}
	opts.dryRun = true
	dry, _, readonly := bindNamedSecrets(ctx, store, store, []string{name}, opts)
	denied(readonly.Create(dry, record))
	denied(destination.Create(dry, record))
	cancel()
	denied(destination.Create(context.WithoutCancel(ctx), record))
}
