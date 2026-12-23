//go:build e2e

package api_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestKVSecondaryBestEffortStartup(t *testing.T) {
	binary := os.Getenv("E2E_KV_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_KV_SERVER_BINARY to the absolute path of ccplant-server")
	}

	var secondaryRequests atomic.Int64
	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondaryRequests.Add(1)
		http.Error(w, "secondary unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(secondary.Close)

	dir := t.TempDir()
	redisBinary, err := exec.LookPath("redis-server")
	if err != nil {
		t.Fatal(err)
	}
	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, redisBinary, nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)

	addr := brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, binary, []string{
		"AGENTAPI_KV_STORE_PRIMARY_BACKEND=libsql",
		"AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL=file://" + filepath.Join(dir, "primary.db"),
		"AGENTAPI_KV_STORE_SECONDARY_BACKEND=libsql",
		"AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL=" + secondary.URL,
		"AGENTAPI_KV_STORE_REPLICATION_MODE=best_effort",
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
	}, "--port", port)
	waitForBrokerFixture(t, "http://"+addr+"/health")
	if secondaryRequests.Load() == 0 {
		t.Fatal("server became healthy without attempting to contact the secondary")
	}
}
