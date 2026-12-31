//go:build e2e

package api_test

import (
	"bufio"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestShareInventory(t *testing.T) {
	binary := os.Getenv("E2E_PROXY_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_PROXY_SERVER_BINARY to an absolute ccplant-server executable path")
	}
	dir := t.TempDir()
	// Keep fixture output private even on failure.
	start := func(output *os.File, name string, env []string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "LD_LIBRARY_PATH=" + os.Getenv("LD_LIBRARY_PATH"), "HOME=" + dir}, env...)
		if output != nil {
			cmd.Stdout, cmd.Stderr = output, output
		}
		if err := cmd.Start(); err != nil {
			t.Fatal("cannot start share inventory fixture")
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	redisAddr := brokerFixtureAddress(t)
	host, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	start(nil, "redis-server", nil, "--bind", host, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)

	logs, err := os.CreateTemp(dir, "inventory-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	addr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "proxy.sqlite")
	start(logs, binary, []string{
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_KV_STORE_DATABASE_URL=" + path,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_AUTH_ADMIN_KEY=fixture-admin-key",
		"AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY=fixture-execution-key",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner-key",
	}, "--port", port, "--metrics-port", "0")
	waitForBrokerFixture(t, "http://"+addr+"/health")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const shares = `{"shares":{
 "old":{"token":"old","session_id":"s1","expires_at":"2000-01-01T00:00:00Z"},
 "live":{"token":"live","session_id":"s2","expires_at":"2099-01-01T00:00:00Z"},
 "forever":{"token":"forever","session_id":"s3"},
 "modern":{"token":"modern","session_id":"s4","mode":"read_only"},
 "write":{"token":"write","session_id":"s5","mode":"read_write"}},
 "session_to_token":{"s1":"old","s2":"live","s3":"forever","s4":"modern","s5":"write"}}`
	_, err = db.Exec(`INSERT INTO agentapi_share_secrets(namespace,key,version,value,updated_at,metadata)
 VALUES ('default','agentapi-session-shares',1,
 CAST(json_object('data',json_object('shares.json',?)) AS BLOB),?,
 '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/share-secret":"true"}}')`,
		base64.StdEncoding.EncodeToString([]byte(shares)), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal("cannot seed isolated share fixture")
	}
	// Read through a separate descriptor so polling never changes the writer offset.
	reader, err := os.Open(logs.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	lines := bufio.NewReader(reader)
	deadline := time.Now().Add(16 * time.Minute)
	for time.Now().Before(deadline) {
		line, err := lines.ReadString('\n')
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal("cannot read fixture output")
			}
			time.Sleep(5 * time.Second)
			continue
		}
		if _, counts, found := strings.Cut(line, "[SHARE_INVENTORY] "); found {
			if counts != "legacy_unexpired=1 legacy_no_expiry=1 legacy_expired=1 current_settings=2\n" {
				t.Fatal("unexpected share inventory output")
			}
			return
		}
	}
	t.Fatal("no share inventory within 16 minutes")
}
