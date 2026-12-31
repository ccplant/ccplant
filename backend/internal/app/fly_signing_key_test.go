package app

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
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
	cfg.KubernetesSession.ProvisionerToken = "configured"
	if store, err := bootstrapFlySigningKey(cfg, "test"); store != nil || err != nil || cfg.KubernetesSession.ProvisionerToken != "configured" {
		t.Fatal("explicit key must take precedence")
	}
	cfg.KubernetesSession.ProvisionerToken = ""
	cfg.KVStore.Secondary = &config.KVStoreBackendConfig{Backend: "libsql"}
	if _, err := bootstrapFlySigningKey(cfg, "test"); err == nil {
		t.Fatal("plaintext replication accepted")
	}
}
