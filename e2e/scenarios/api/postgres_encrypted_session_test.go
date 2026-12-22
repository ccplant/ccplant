//go:build e2e

package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresEncryptedSessionRoundTrip(t *testing.T) {
	databaseURL := strings.TrimSpace(os.Getenv("E2E_POSTGRES_DATABASE_URL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_PARAM_POSTGRES_NAMESPACE"))
	keyID := strings.TrimSpace(os.Getenv("E2E_PARAM_POSTGRES_KEY_ID"))
	if databaseURL == "" || namespace == "" || keyID == "" {
		t.Fatal("E2E_POSTGRES_DATABASE_URL, E2E_PARAM_POSTGRES_NAMESPACE, and E2E_PARAM_POSTGRES_KEY_ID are required")
	}

	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to Fly Managed Postgres: %v", err)
	}

	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		pool = "fly-dev"
	}
	waitForPostgresSessionPool(t, client(t), pool, 3*time.Minute)

	runProfileSecretAccessWithProof(t, false, func(settingsName, _ string, plaintext string) {
		t.Helper()
		var rawValue, rawMetadata string
		err := db.QueryRowContext(t.Context(), `SELECT convert_from(value, 'UTF8'), metadata::text
FROM agentapi_records WHERE kind = 'secret' AND namespace = $1 AND key = $2`, namespace, postgresSettingsKey(settingsName)).
			Scan(&rawValue, &rawMetadata)
		if err != nil {
			t.Fatalf("settings Secret was not written to PostgreSQL: %v", err)
		}
		var envelope struct {
			Format     string `json:"format"`
			KeyID      string `json:"key_id"`
			WrappedDEK string `json:"wrapped_dek"`
			Nonce      string `json:"nonce"`
			Ciphertext string `json:"ciphertext"`
		}
		if err := json.Unmarshal([]byte(rawValue), &envelope); err != nil {
			t.Fatalf("PostgreSQL value is not an encryption envelope: %v", err)
		}
		if envelope.Format != "agentapi-kv-envelope/v1" || envelope.KeyID != keyID ||
			envelope.WrappedDEK == "" || envelope.Nonce == "" || envelope.Ciphertext == "" {
			t.Fatalf("unexpected PostgreSQL encryption envelope: format=%q key_id=%q", envelope.Format, envelope.KeyID)
		}
		if strings.Contains(rawValue, plaintext) || strings.Contains(rawMetadata, plaintext) {
			t.Fatal("PostgreSQL raw row contains the plaintext settings Secret")
		}
	})
}

func waitForPostgresSessionPool(t *testing.T, c interface {
	Do(context.Context, string, string, any, any, ...int) error
}, pool string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var status struct {
			Managers []struct {
				Pools  []string `json:"pools"`
				Online bool     `json:"online"`
			} `json:"session_managers"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := c.Do(ctx, http.MethodGet, "/session-pools/status", nil, &status, http.StatusOK)
		cancel()
		if err == nil {
			for _, manager := range status.Managers {
				if manager.Online && slices.Contains(manager.Pools, pool) {
					return
				}
			}
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("session pool %q did not become online after PostgreSQL migration", pool)
		}
		time.Sleep(2 * time.Second)
	}
}

var nonSecretNameCharacter = regexp.MustCompile(`[^a-z0-9-]`)
var repeatedSecretNameDash = regexp.MustCompile(`-+`)

func postgresSettingsKey(settingsName string) string {
	const prefix = "agentapi-settings-"
	sanitized := nonSecretNameCharacter.ReplaceAllString(strings.ToLower(settingsName), "-")
	sanitized = repeatedSecretNameDash.ReplaceAllString(strings.Trim(sanitized, "-"), "-")
	if len(sanitized) > 253-len(prefix) {
		sanitized = sanitized[:253-len(prefix)]
	}
	return prefix + sanitized
}
