//go:build e2e

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestKVBackfillSecret(t *testing.T) {
	binary := os.Getenv("E2E_KV_SERVER_BINARY")
	if binary == "" {
		t.Fatal("E2E_KV_SERVER_BINARY must point to a ccplant-server binary")
	}
	dir := t.TempDir()
	postgresURL := startBackfillPostgres(t, dir)
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/fixture/secrets/operational" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"fixture","name":"operational","resourceVersion":"1"},"data":{"token":"Zml4dHVyZQ=="}}`)
	}))
	t.Cleanup(kube.Close)

	kubeconfig := filepath.Join(dir, "kubeconfig")
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: fixture
  cluster:
    server: %s
users:
- name: fixture
  user: {}
contexts:
- name: fixture
  context:
    cluster: fixture
    user: fixture
current-context: fixture
`, kube.URL)
	if err := os.WriteFile(kubeconfig, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	var env []string
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "AGENTAPI_KV_") && !strings.HasPrefix(item, "KUBECONFIG=") {
			env = append(env, item)
		}
	}
	env = append(env, "KUBECONFIG="+kubeconfig)
	storeEnv := func(role, backend, databaseURL, key string) []string {
		prefix := "AGENTAPI_KV_STORE_" + strings.ToUpper(role) + "_"
		return []string{
			prefix + "BACKEND=" + backend,
			prefix + "DATABASE_URL=" + databaseURL,
			prefix + "ENCRYPTION_ACTIVE_KEY_ID=" + role,
			prefix + "ENCRYPTION_KEYS=" + fmt.Sprintf(`{"%s":"%s"}`, role, key),
		}
	}
	primary := storeEnv("primary", "libsql-encrypted", "file://"+filepath.Join(dir, "primary.db"), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secondary := storeEnv("secondary", "postgres-encrypted", postgresURL, "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")

	run := func(extraEnv []string, wantStatus string, flags ...string) {
		t.Helper()
		args := []string{"kv-store", "backfill-secret", "operational", "--namespace", "fixture", "--output", "json"}
		cmd := exec.CommandContext(t.Context(), binary, append(args, flags...)...)
		cmd.Env = append(append([]string{}, env...), extraEnv...)
		out, err := cmd.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Fatalf("backfill %v: %v\n%s", flags, err, exit.Stderr)
			}
			t.Fatalf("backfill %v: %v", flags, err)
		}
		var result struct {
			Selected int
			Entries  []struct {
				Key, Status string
			}
		}
		if err := json.Unmarshal(out, &result); err != nil {
			t.Fatalf("decode backfill result: %v\n%s", err, out)
		}
		if result.Selected != 1 || len(result.Entries) != 1 || result.Entries[0].Key != "operational" || result.Entries[0].Status != wantStatus {
			t.Fatalf("backfill %v: expected %q for operational Secret, got %s", flags, wantStatus, out)
		}
	}

	run(primary, "copied")
	stores := append(append([]string{}, primary...), secondary...)
	run(stores, "copied", "--destination-namespace", "legacy")
	run(stores, "would-copy", "--from", "primary", "--to", "secondary", "--dry-run")
	run(stores, "copied", "--from", "primary", "--to", "secondary")
	run(stores, "skipped", "--from", "secondary", "--to", "primary")
	run(stores, "copied", "--from", "secondary", "--to", "primary", "--destination-namespace", "reverse")
	run(stores, "skipped", "--from", "secondary", "--to", "primary", "--destination-namespace", "reverse")
}

func startBackfillPostgres(t *testing.T, dir string) string {
	t.Helper()
	binDir := os.Getenv("E2E_KV_POSTGRES_BIN_DIR")
	if binDir == "" {
		t.Fatal("E2E_KV_POSTGRES_BIN_DIR must point to the directory containing initdb and pg_ctl")
	}
	dataDir := filepath.Join(dir, "postgres")
	cmd := exec.CommandContext(t.Context(), filepath.Join(binDir, "initdb"), "-D", dataDir,
		"--username=fixture", "--auth-local=trust", "--auth-host=reject", "--no-locale")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize PostgreSQL fixture: %v\n%s", err, out)
	}
	pgctl := filepath.Join(binDir, "pg_ctl")
	t.Cleanup(func() {
		cmd := exec.Command(pgctl, "-D", dataDir, "-m", "immediate", "-w", "stop")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("stop PostgreSQL fixture: %v\n%s", err, out)
		}
	})
	cmd = exec.CommandContext(t.Context(), pgctl, "-D", dataDir, "-l", filepath.Join(dir, "postgres.log"),
		"-o", fmt.Sprintf("-c listen_addresses='' -k '%s'", dir), "-w", "start")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start PostgreSQL fixture: %v\n%s", err, out)
	}
	query := url.Values{"host": {dir}, "sslmode": {"disable"}}
	return "postgresql://fixture@/postgres?" + query.Encode()
}
