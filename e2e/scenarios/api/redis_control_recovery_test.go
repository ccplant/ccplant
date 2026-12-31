//go:build e2e

package api_test

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRedisControlStartupRecovery(t *testing.T) {
	// Share durable registration, but isolate the second API's Redis outage
	// from the healthy fixture. Only local child processes are affected.
	healthy, db := githubFixtureServer(t)
	owner := healthy.WithBearer("gho_fixture_admin")
	var reg struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Token string `json:"registration_token"`
	}
	request(t, owner, "POST", "/session-managers/registration-tokens", map[string]string{"name": apitest.UniqueName(), "scope": "user"}, &reg, 201)
	var credential struct {
		Token string `json:"connection_token"`
	}
	request(t, owner, "POST", "/session-managers/enroll", map[string]string{"instance_id": apitest.UniqueName(), "registration_token": reg.Token}, &credential, 200)
	if reg.Manager.ID == "" || credential.Token == "" {
		t.Fatal("missing manager credentials")
	}
	dir := t.TempDir()
	addr, redisAddr := brokerFixtureAddress(t), brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, os.Getenv("E2E_PROXY_SERVER_BINARY"), []string{
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_KV_STORE_BACKEND=libsql",
		"AGENTAPI_KV_STORE_DATABASE_URL=" + db,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_EXECUTION_TOKEN_SIGNING_KEY=fixture-execution-key",
		"AGENTAPI_K8S_SESSION_PROVISIONER_TOKEN=fixture-provisioner-key",
	}, "--port", port)
	recovering := apitest.Client{BaseURL: "http://" + addr, HTTP: http.DefaultClient}
	waitForBrokerFixture(t, recovering.BaseURL+"/health")
	check := func(api apitest.Client, heartbeatStatus, commandStatus int) {
		t.Helper()
		manager := api.WithBearer(credential.Token)
		request(t, manager, "POST", "/internal/session-managers/"+url.PathEscape(reg.Manager.ID)+"/heartbeat", map[string]any{}, nil, heartbeatStatus)
		request(t, manager, "GET", "/internal/external-session-manager/control/commands?wait=100ms", nil, nil, commandStatus)
	}
	check(healthy, 200, 204)
	check(recovering, 503, 503)
	host, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", host, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)
	check(recovering, 200, 204)
	check(healthy, 200, 204)
}
