//go:build e2e

package api_test

import (
	"bufio"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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
	metricsAddr := brokerFixtureAddress(t)
	_, metricsPort, err := net.SplitHostPort(metricsAddr)
	if err != nil {
		t.Fatal(err)
	}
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
	}, "--port", port, "--metrics-port", metricsPort)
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
	checkRedisMetrics(t, metricsAddr, false)
	host, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "redis.sock")
	startBrokerFixture(t, dir, "redis-server", nil, "--unixsocket", socket, "--bind", host, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)
	check(recovering, 200, 204)
	before := checkRedisMetrics(t, metricsAddr, true)

	// Only the child Redis listens on this private socket. Pause longer than
	// the API's 8s heartbeat deadline, with automatic release even on failure.
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	command := func(cmd, want string) {
		t.Helper()
		if _, err := conn.Write([]byte(cmd + "\r\n")); err != nil {
			t.Fatal(err)
		}
		reply, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if reply != want+"\r\n" {
			t.Fatal("unexpected fixture Redis response")
		}
	}
	command("CLIENT PAUSE 12000 ALL", "+OK")
	started := time.Now()
	manager := recovering.WithBearer(credential.Token)
	request(t, manager, "POST", "/internal/session-managers/"+url.PathEscape(reg.Manager.ID)+"/heartbeat", map[string]any{}, nil, http.StatusServiceUnavailable, http.StatusGatewayTimeout)
	unavailable := time.Since(started)
	command("PING", "+PONG")
	resumed := time.Now()
	check(recovering, 200, 204)
	completed := time.Now()
	after := checkRedisMetrics(t, metricsAddr, true)
	if after <= before {
		t.Fatalf("Redis recovery counter did not increase: %g -> %g", before, after)
	}
	t.Logf("Redis pause to heartbeat failure: %s, pause to successful heartbeat and command poll: %s, from PONG: %s, recoveries: %g -> %g", unavailable, completed.Sub(started), completed.Sub(resumed), before, after)
	check(healthy, 200, 204)
}

func checkRedisMetrics(t *testing.T, addr string, recovered bool) float64 {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics status %d", resp.StatusCode)
	}
	// Only fixed Redis labels and numeric histogram bounds are allowed.
	bucket := regexp.MustCompile(`^recovery_seconds_bucket\{reason="control_redis",le="([0-9]+(\.[0-9]+)?|\+Inf)"\}$`)
	values := map[string]float64{}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "agentapi_resilience_")
		if !ok {
			continue
		}
		key, raw, _ := strings.Cut(line, " ")
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatal("invalid resilience sample")
		}
		switch key {
		case `transitions_total{outcome="degraded",reason="runner_inventory"}`,
			`transitions_total{outcome="recovered",reason="runner_inventory"}`,
			`transitions_total{outcome="timeout",reason="initial_claim_timeout"}`,
			`transitions_total{outcome="error",reason="resume_pod_missing"}`,
			`transitions_total{outcome="error",reason="resume_pod_failed"}`:
			if value != 0 {
				t.Fatal("unexpected non-Redis transition")
			}
		case `transitions_total{outcome="degraded",reason="control_redis"}`,
			`transitions_total{outcome="recovered",reason="control_redis"}`,
			`recovery_seconds_count{reason="control_redis"}`,
			`recovery_seconds_sum{reason="control_redis"}`:
			values[key] = value
		default:
			if !bucket.MatchString(key) {
				t.Fatal("unexpected resilience metric or labels")
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if values[`transitions_total{outcome="degraded",reason="control_redis"}`] < 1 {
		t.Fatal("missing Redis degradation")
	}
	count := values[`transitions_total{outcome="recovered",reason="control_redis"}`]
	if (count > 0) != recovered || (values[`recovery_seconds_count{reason="control_redis"}`] > 0) != recovered || (values[`recovery_seconds_sum{reason="control_redis"}`] > 0) != recovered {
		t.Fatalf("unexpected Redis recovery metrics, expected recovered=%t", recovered)
	}
	return count
}
