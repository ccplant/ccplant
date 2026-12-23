//go:build e2e

package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestGitHubBrokerCleanup(t *testing.T) {
	server, worker := os.Getenv("E2E_BROKER_SERVER_BINARY"), os.Getenv("E2E_WORKER_BINARY")
	if !filepath.IsAbs(server) || !filepath.IsAbs(worker) {
		t.Fatal("set E2E_BROKER_SERVER_BINARY and E2E_WORKER_BINARY to absolute executable paths")
	}

	dir := t.TempDir()
	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)

	const token = "broker-cleanup-fixture-token"
	const namespace = "broker-cleanup-test"
	dbPath := filepath.Join(dir, "broker.sqlite")
	apiAddr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(apiAddr)
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + apiAddr
	startBrokerFixture(t, dir, server, []string{
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_KV_STORE_DATABASE_URL=" + dbPath,
		"AGENTAPI_KV_STORE_NAMESPACE=" + namespace,
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_WORKER_CONTROL_TOKEN=" + token,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
	}, "--port", port)
	waitForBrokerFixture(t, baseURL+"/health")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	fixtures := []struct {
		name   string
		record []byte
	}{
		{"github-broker-expired", []byte(fmt.Sprintf(`{"expires_at":%q}`, now.Add(-time.Hour).Format(time.RFC3339)))},
		{"github-broker-active", []byte(fmt.Sprintf(`{"expires_at":%q}`, now.Add(time.Hour).Format(time.RFC3339)))},
		{"github-broker-unknown-expiry", []byte(`{}`)},
	}
	const leaseLabel = "agentapi.ccplant.io/github-broker-lease"
	labels := map[string]string{leaseLabel: "true"}
	metadata := `{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.ccplant.io/github-broker-lease":"true"}}`
	for _, fixture := range fixtures {
		value, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"name": fixture.name, "namespace": namespace, "labels": labels},
			"data":     map[string][]byte{"record.json": fixture.record},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO agentapi_github_broker_leases
(namespace, key, version, value, updated_at, metadata) VALUES (?, ?, 1, ?, ?, ?)`,
			namespace, fixture.name, value, now.Format(time.RFC3339Nano), metadata); err != nil {
			t.Fatal(err)
		}
	}
	leaseExists := func(name string) bool {
		t.Helper()
		var exists bool
		err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM agentapi_github_broker_leases WHERE namespace = ? AND key = ?)`, namespace, name).Scan(&exists)
		if err != nil {
			t.Fatal(err)
		}
		return exists
	}
	cleanup := func(bearer string, wantStatus int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, baseURL+"/internal/worker/github-broker/cleanup", nil)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantStatus {
			t.Fatalf("cleanup HTTP status = %d, want %d", resp.StatusCode, wantStatus)
		}
	}
	cleanup("", http.StatusUnauthorized)
	if !leaseExists(fixtures[0].name) {
		t.Fatal("unauthenticated cleanup removed the expired lease")
	}

	startBrokerFixture(t, dir, worker, []string{
		"AGENTAPI_WORKER_CONTROL_API_URL=" + baseURL,
		"AGENTAPI_WORKER_CONTROL_TOKEN=" + token,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
	}, "worker")
	deadline := time.Now().Add(15 * time.Second)
	for leaseExists(fixtures[0].name) {
		if time.Now().After(deadline) {
			t.Fatal("worker did not remove the expired lease")
		}
		time.Sleep(100 * time.Millisecond)
	}
	cleanup(token, http.StatusNoContent)
	for _, fixture := range fixtures[1:] {
		if !leaseExists(fixture.name) {
			t.Fatalf("cleanup removed %s", fixture.name)
		}
	}
}
