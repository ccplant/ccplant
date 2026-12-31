//go:build e2e

package api_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Deny only EXISTS in a private Redis. The elected reconciler keeps running
// while its control-lease lookups fail. Restoring EXISTS provides a positive
// control: the exact same runtime really is absent and must then be reclaimed.
func TestSessionRuntimeLease(t *testing.T) {
	binary := os.Getenv("E2E_PROXY_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_PROXY_SERVER_BINARY to an absolute ccplant-server path")
	}
	dir := t.TempDir()
	redisAddr := brokerFixtureAddress(t)
	host, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", host, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)
	conn, err := net.DialTimeout("tcp", redisAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	setExists := func(rule string) {
		t.Helper()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "ACL SETUSER default %s\r\n", rule); err != nil {
			t.Fatal(err)
		}
		if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "+OK\r\n" {
			t.Fatalf("private Redis ACL: %q %v", line, err)
		}
	}
	setExists("-exists")
	addr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "proxy.sqlite")
	serverDir := t.TempDir()
	startBrokerFixture(t, serverDir, binary, []string{
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_KV_STORE_DATABASE_URL=" + path,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_AUTH_ADMIN_KEY=fixture-admin-key",
		"AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY=fixture-execution-key",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner-key",
		"AGENTAPI_SESSION_ROUTE_RECONCILER_ENABLED=true",
		"AGENTAPI_SESSION_ROUTE_RECONCILER_INTERVAL=1s",
		"AGENTAPI_SESSION_ROUTE_RECONCILER_RUNTIME_DISCONNECT_GRACE=2s",
	}, "--port", port, "--metrics-port", "0")
	waitForBrokerFixture(t, "http://"+addr+"/health")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedRuntimeLease(t, db)
	logs, err := filepath.Glob(filepath.Join(serverDir, "fixture-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatal("expected a single private server log")
	}
	recovered := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(logs[0])
		if err != nil {
			t.Fatal(err)
		}
		var routes, allocations int
		err = db.QueryRow("SELECT (SELECT count(*) FROM agentapi_session_routes WHERE key='agentapi-session-route-lease'),(SELECT count(*) FROM agentapi_session_allocations)").Scan(&routes, &allocations)
		if err != nil {
			t.Fatal(err)
		}
		if !recovered {
			if routes != 1 || allocations != 1 || bytes.Contains(data, []byte("runtime_lost:1")) {
				t.Fatal("lease lookup failure reclaimed live session")
			}
			if bytes.Count(data, []byte("connection_errors=1")) >= 5 {
				setExists("+exists")
				recovered = true
			}
		} else if routes == 0 && bytes.Contains(data, []byte("runtime_lost:1")) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("expected five failed probe passes then confirmed loss after Redis recovery (recovered=%v)", recovered)
}

func seedRuntimeLease(t *testing.T, db *sql.DB) {
	t.Helper()
	hash := func(id string) string { sum := sha256.Sum256([]byte(id)); return fmt.Sprintf("%x", sum[:8]) }
	for _, row := range []struct{ table, key, kind, payload string }{
		{"agentapi_session_managers", "agentapi-session-manager-" + hash("manager"), "manager", `{"id":"manager","enabled":true}`},
		{"agentapi_session_runners", "agentapi-session-runner-" + hash("runner"), "runner", `{"id":"runner","manager_id":"manager","pool":"pool","status":"running"}`},
		{"agentapi_session_allocations", "agentapi-session-allocation-pool-" + hash("lease"), "allocation", `{"session_id":"lease","allocation_id":"alloc","generation":1,"manager_id":"manager","runner_id":"runner","pool":"pool","runtime_token_hash":"hash","status":"running"}`},
		{"agentapi_session_routes", "agentapi-session-route-lease", "route", `{"session_id":"lease","allocation_id":"alloc","generation":1,"manager_id":"manager","remote_session_id":"runner","pool":"pool","runtime_token_hash":"hash","transport":"direct_session_runtime","user_id":"owner","scope":"user","status":"running","status_updated_at":"2020-01-01T00:00:00Z","tags":{"session_ttl":"1h"}}`},
	} {
		labels := map[string]string{"agentapi.proxy/session-runner-resource": row.kind}
		field := "resource.json"
		if row.kind == "route" {
			labels = map[string]string{"agentapi.proxy/session-route": "true"}
			field = "route.json"
		}
		doc, err := json.Marshal(map[string]any{"kind": "Secret", "apiVersion": "v1", "metadata": map[string]any{"name": row.key, "namespace": "default", "labels": labels}, "data": map[string][]byte{field: []byte(row.payload)}})
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := json.Marshal(map[string]any{"format": "agentapi-kv-metadata/v1", "labels": labels})
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec("INSERT INTO "+row.table+" (namespace,key,version,value,updated_at,metadata) VALUES ('default',?,1,?,?,?)", row.key, doc, time.Now().UTC().Format(time.RFC3339Nano), string(metadata))
		if err != nil {
			t.Fatal(err)
		}
	}
}
