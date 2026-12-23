//go:build e2e

package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

func TestKVStoreMigrateKMSCache(t *testing.T) {
	binary := os.Getenv("E2E_KV_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_KV_SERVER_BINARY to the absolute path of ccplant-server")
	}

	var mu sync.Mutex
	keys := map[string]string{}
	decrypts := 0
	kms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Plaintext, CiphertextBlob string
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode KMS request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		response := map[string]string{}
		switch r.Header.Get("X-Amz-Target") {
		case "TrentService.Encrypt":
			// Use opaque fixture ciphertext, with the synthetic keys held in memory.
			blob := fmt.Sprintf("AAAA%04d", len(keys))
			keys[blob] = request.Plaintext
			response["CiphertextBlob"] = blob
		case "TrentService.Decrypt":
			decrypts++
			plaintext, ok := keys[request.CiphertextBlob]
			if !ok {
				t.Error("KMS fixture received an unknown ciphertext")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			response["Plaintext"] = plaintext
		default:
			t.Errorf("unexpected KMS operation: %s", r.Header.Get("X-Amz-Target"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("write KMS response: %v", err)
		}
	}))
	t.Cleanup(kms.Close)

	runMigrate := func(t *testing.T, primary, secondary string, options ...string) int {
		t.Helper()
		args := []string{"kv-store", "migrate", "--namespace", "cache-test", "--reconcile",
			"--primary-database-url", "file:" + primary, "--secondary-database-url", "file:" + secondary}
		cmd := exec.CommandContext(t.Context(), binary, append(args, options...)...)
		cmd.Env = []string{"AWS_ENDPOINT_URL_KMS=" + kms.URL, "AWS_ACCESS_KEY_ID=fixture",
			"AWS_SECRET_ACCESS_KEY=fixture", "AWS_EC2_METADATA_DISABLED=true"}
		mu.Lock()
		before := decrypts
		mu.Unlock()
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("kv-store migrate: %v\n%s", err, output)
		}
		mu.Lock()
		defer mu.Unlock()
		return decrypts - before
	}

	dir := t.TempDir()
	source := filepath.Join(dir, "source.db")
	encrypted := filepath.Join(dir, "encrypted.db")
	runMigrate(t, source, filepath.Join(dir, "unused.db"),
		"--primary-backend", "libsql", "--secondary-backend", "libsql", "--dry-run")

	const scopes = 129
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for i := 0; i <= scopes; i++ {
		// The final record revisits the first scope after more than 128 distinct scopes.
		labels := fmt.Sprintf(`{"agentapi.proxy/team-id":"fixture-%03d"}`, i%scopes)
		document := []byte(`{"metadata":{"labels":` + labels + `}}`)
		metadata := `{"format":"agentapi-kv-metadata/v1","labels":` + labels + "}"
		if _, err := db.ExecContext(t.Context(), `INSERT INTO agentapi_extension_records
			(kind, namespace, key, version, value, updated_at, metadata)
			VALUES ('secret', 'cache-test', ?, 1, ?, CURRENT_TIMESTAMP, ?)`,
			fmt.Sprintf("cache-test-%03d", i), document, metadata); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, destination string
		flags             []string
		wantCacheMiss     bool
	}{
		{name: "default", destination: encrypted},
		{name: "override", destination: filepath.Join(dir, "small-cache.db"), flags: []string{"--branch-cache-max-entries", "1"}, wantCacheMiss: true},
	} {
		t.Run(tc.name+" destination", func(t *testing.T) {
			options := []string{"--primary-backend", "libsql", "--secondary-backend", "libsql-encrypted",
				"--encryption-provider", "aws-kms-branch-scoped", "--encryption-kms-region", "us-east-1",
				"--encryption-active-key-id", "fixture", "--encryption-keys-json", `{"fixture":"alias/fixture"}`}
			if got := runMigrate(t, source, tc.destination, append(options, tc.flags...)...); (got > 0) != tc.wantCacheMiss {
				t.Fatalf("KMS decrypt calls = %d, want cache miss: %t", got, tc.wantCacheMiss)
			}
		})
	}

	t.Run("source", func(t *testing.T) {
		options := []string{"--primary-backend", "libsql-encrypted", "--secondary-backend", "libsql", "--dry-run",
			"--primary-encryption-provider", "aws-kms-branch-scoped", "--primary-encryption-kms-region", "us-east-1",
			"--primary-encryption-active-key-id", "fixture", "--primary-encryption-keys-json", `{"fixture":"alias/fixture"}`}
		if got := runMigrate(t, encrypted, source, options...); got != scopes {
			t.Fatalf("default KMS decrypt calls = %d, want %d", got, scopes)
		}
		if got := runMigrate(t, encrypted, source, append(options, "--branch-cache-max-entries", "1")...); got <= scopes {
			t.Fatalf("one-entry cache made %d KMS decrypt calls, want more than %d", got, scopes)
		}
	})

	for _, command := range []string{"migrate", "verify", "backfill-secret"} {
		t.Run(command+" rejects zero", func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, "kv-store", command, "--branch-cache-max-entries", "0")
			if command == "backfill-secret" {
				cmd.Args = append(cmd.Args, "fixture")
			}
			cmd.Env = []string{}
			output, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(output), "--branch-cache-max-entries must be positive") {
				t.Fatalf("expected cache limit validation: %v\n%s", err, output)
			}
		})
	}
}
