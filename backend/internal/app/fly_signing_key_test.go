package app

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqlpool"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestFlySigningKeyRestart(t *testing.T) {
	t.Setenv("FLY_APP_NAME", "ccplant-api-pr-123")
	path := filepath.Join(t.TempDir(), "key.db")
	key := func() string {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	master := key()
	start := func(k string) (*config.Config, error) {
		cfg := config.DefaultConfig()
		cfg.KVStore.Primary = &config.KVStoreBackendConfig{
			Backend:     "libsql-encrypted",
			DatabaseURL: "file://" + path,
			Encryption: config.KVStoreEncryptionConfig{
				ActiveKeyID: "test", Keys: map[string]string{"test": k},
			},
		}
		store, err := bootstrapFlySigningKey(cfg, "test")
		if err == nil {
			err = store.Close()
		}
		return cfg, err
	}
	first, err := start(master)
	if err != nil {
		t.Fatal(err)
	}
	token := first.KubernetesSession.ProvisionerToken
	if token == "" {
		t.Fatal("missing signing key")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString([]byte(token)))) {
		t.Fatal("signing key exposed in database")
	}
	// Simulate an upgrade from the original fallback table. Capture only
	// ciphertext so we can check that migration does not rotate the envelope.
	db, err := libsqlpool.Open("file://"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	const query = `SELECT value FROM agentapi_encryption_keys WHERE namespace='test' AND key='ccplant-api-signing-ccplant-api-pr-123'`
	var before, after []byte
	if err := db.QueryRowContext(t.Context(), query).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(t.Context(), `
INSERT INTO agentapi_extension_records (kind,namespace,key,version,value,updated_at,owner_scope,metadata)
SELECT 'secret',namespace,key,version,value,updated_at,owner_scope,metadata FROM agentapi_encryption_keys;
DROP TABLE agentapi_encryption_keys;`); err != nil {
		t.Fatal(err)
	}
	if bad, err := start(key()); err == nil || bad.KubernetesSession.ProvisionerToken != "" {
		t.Fatal("wrong encryption key must fail closed")
	}
	second, err := start(master)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), query).Scan(&after); err != nil {
		t.Fatal(err)
	}
	var oldRows int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agentapi_extension_records WHERE key='ccplant-api-signing-ccplant-api-pr-123'`).Scan(&oldRows); err != nil {
		t.Fatal(err)
	}
	if oldRows != 0 || !bytes.Equal(before, after) {
		t.Fatal("signing key migration left a duplicate or changed the ciphertext")
	}
	proof := func(c *config.Config) string {
		return auth.SessionBrokerIdentity(c.KubernetesSession.ProvisionerToken, "session", "owner", "control", map[string]bool{"attached": true})
	}
	if proof(first) == "" || proof(first) != proof(second) {
		t.Fatal("session identity changed after restart")
	}
	t.Setenv("FLY_APP_NAME", "ccplant-api-pr-456")
	other, err := start(master)
	if err != nil {
		t.Fatal(err)
	}
	if proof(first) == proof(other) {
		t.Fatal("different deployments shared a signing key")
	}
}

func TestFlySigningKeyConfiguration(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.KVStore.Backend = "libsql-encrypted"
	t.Setenv("FLY_APP_NAME", "")
	if store, err := bootstrapFlySigningKey(cfg, "test"); store != nil || err != nil {
		t.Fatal("non-Fly configuration changed")
	}
	t.Setenv("FLY_APP_NAME", "ccplant-api-production")
	cfg.KVStore.Secondary = &config.KVStoreBackendConfig{Backend: "libsql"}
	if _, err := bootstrapFlySigningKey(cfg, "test"); err == nil {
		t.Fatal("plaintext replication accepted")
	}
}

func TestFlySigningKeyImport(t *testing.T) {
	t.Setenv("FLY_APP_NAME", "ccplant-api-pr-123")
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var material [32]byte
	if _, err := rand.Read(material[:]); err != nil {
		t.Fatal(err)
	}
	master := base64.StdEncoding.EncodeToString(material[:])
	start := func(initial string) (string, error) {
		t.Setenv("AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN", initial)
		cfg, err := config.LoadConfig(file)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.KubernetesSession.ProvisionerToken != initial {
			t.Fatal("provisioner token not loaded from environment")
		}
		cfg.KVStore = config.KVStoreConfig{Backend: "libsql-encrypted", DatabaseURL: "file://" + filepath.Join(dir, "import.db"),
			Encryption: config.KVStoreEncryptionConfig{ActiveKeyID: "test", Keys: map[string]string{"test": master}}}
		store, err := bootstrapFlySigningKey(cfg, "test")
		if err != nil {
			return "", err
		}
		if store == nil {
			t.Fatal("signing store not opened")
		}
		return cfg.KubernetesSession.ProvisionerToken, store.Close()
	}
	const original = "opaque-test-value+/= with spaces "
	for _, input := range []string{original, original, ""} {
		got, err := start(input)
		if err != nil {
			t.Fatal(err)
		}
		if got != original {
			t.Fatal("key changed during import or restart")
		}
	}
	const other = "different-test-value"
	if _, err := start(other); err == nil || strings.Contains(err.Error(), original) || strings.Contains(err.Error(), other) {
		t.Fatal("expected mismatch rejection without key disclosure")
	}
	if got, err := start(""); err != nil || got != original {
		t.Fatal("mismatch changed the stored key")
	}
}
