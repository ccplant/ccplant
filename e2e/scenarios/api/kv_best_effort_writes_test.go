//go:build e2e

package api_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestKVBestEffortWritesDuringSecondaryOutage(t *testing.T) {
	binary := os.Getenv("E2E_KV_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_KV_SERVER_BINARY to the absolute path of ccplant-server")
	}
	dir := t.TempDir()
	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)

	pgAddr := brokerFixtureAddress(t)
	pgHost, pgPort, err := net.SplitHostPort(pgAddr)
	if err != nil {
		t.Fatal(err)
	}
	pgData := filepath.Join(dir, "postgres")
	if output, err := exec.CommandContext(t.Context(), "initdb", "-D", pgData, "-U", "ccplant", "-A", "trust", "--no-locale").CombinedOutput(); err != nil {
		t.Fatalf("initialize isolated PostgreSQL: %v\n%s", err, output)
	}
	startBrokerFixture(t, dir, "postgres", nil, "-D", pgData, "-h", pgHost, "-p", pgPort, "-k", dir)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, "pg_ctl", "-D", pgData, "-m", "immediate", "-w", "stop").Run(); err != nil {
			t.Errorf("stop isolated PostgreSQL: %v", err)
		}
	})
	pgURL := "postgres://ccplant@" + pgAddr + "/postgres?sslmode=disable"
	db, err := sql.Open("pgx", pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	waitForKVReplicationCondition(t, "PostgreSQL is ready", func(ctx context.Context) bool {
		return db.PingContext(ctx) == nil
	})

	addr, metricsAddr := brokerFixtureAddress(t), brokerFixtureAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	_, metricsPort, err := net.SplitHostPort(metricsAddr)
	if err != nil {
		t.Fatal(err)
	}
	adminKey := uuid.NewString()
	const namespace = "replication-e2e"
	env := []string{
		"AGENTAPI_KV_STORE_NAMESPACE=" + namespace,
		"AGENTAPI_KV_STORE_PRIMARY_BACKEND=libsql-encrypted",
		"AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL=file://" + filepath.Join(dir, "primary.db"),
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_PROVIDER=local",
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID=primary",
		`AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS={"primary":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}`,
		"AGENTAPI_KV_STORE_SECONDARY_BACKEND=postgres-encrypted",
		"AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL=" + pgURL + "&statement_timeout=2000",
		"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_PROVIDER=local",
		"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID=secondary",
		`AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS={"secondary":"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="}`,
		"AGENTAPI_KV_STORE_REPLICATION_MODE=best_effort",
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_AUTH_ADMIN_KEY=" + adminKey,
	}
	startBrokerFixture(t, dir, binary, env, "--port", port, "--metrics-port", metricsPort)
	base := "http://" + addr
	waitForBrokerFixture(t, base+"/health")
	t.Setenv("E2E_TARGET_API_URL", base)
	t.Setenv("E2E_AUTH_TYPE", "api-key")
	t.Setenv("E2E_AUTH_VALUE", adminKey)
	c, err := apitest.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, input, output any, status int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		if err := c.Do(ctx, method, path, input, output, status); err != nil {
			t.Fatalf("%s %s while secondary can stall: %v", method, path, err)
		}
	}
	createManager := func(name string) string {
		t.Helper()
		var created struct {
			Manager struct{ ID string } `json:"manager"`
		}
		do(http.MethodPost, "/session-managers/registration-tokens", map[string]string{"name": name, "scope": "user"}, &created, http.StatusCreated)
		if created.Manager.ID == "" {
			t.Fatal("registration did not return a manager ID")
		}
		return created.Manager.ID
	}

	deleted := createManager("to-delete")
	waitForKVReplicationCondition(t, "initial manager is mirrored", func(ctx context.Context) bool {
		var present bool
		err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM agentapi_session_managers WHERE namespace=$1 AND key=$2)", namespace, kvReplicationManagerKey(deleted)).Scan(&present)
		return err == nil && present
	})
	lock, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	// All destination record locks are stored in this table, so the fixture
	// stalls the same SQL path that previously blocked the API request.
	if _, err := lock.ExecContext(t.Context(), "LOCK TABLE agentapi_config_maps IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	latest := createManager("initial")
	for _, name := range []string{"intermediate", "latest"} {
		do(http.MethodPatch, "/session-managers/"+url.PathEscape(latest), map[string]string{"name": name}, nil, http.StatusOK)
	}
	do(http.MethodDelete, "/session-managers/"+url.PathEscape(deleted), nil, nil, http.StatusNoContent)

	metric := func(ctx context.Context, name string) (float64, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+metricsAddr+"/metrics", nil)
		if err != nil {
			return 0, false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, false
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			return 0, false
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if value, ok := strings.CutPrefix(line, name+" "); ok {
				result, err := strconv.ParseFloat(value, 64)
				return result, err == nil
			}
		}
		return 0, false
	}
	waitForKVReplicationCondition(t, "worker observes a secondary failure", func(ctx context.Context) bool {
		failures, ok := metric(ctx, "ccplant_kv_replication_failures_total")
		return ok && failures > 0
	})
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	waitForKVReplicationCondition(t, "replication queue drains after recovery", func(ctx context.Context) bool {
		depth, ok := metric(ctx, "ccplant_kv_replication_queue_length")
		return ok && depth == 0
	})

	check := exec.CommandContext(t.Context(), binary, "kv-store", "migrate", "--namespace", namespace, "--reconcile", "--dry-run", "--output", "json")
	check.Dir = dir
	check.Env = append([]string{"PATH=" + os.Getenv("PATH"), "LD_LIBRARY_PATH=" + os.Getenv("LD_LIBRARY_PATH"), "HOME=" + dir}, env...)
	output, err := check.Output()
	if err != nil {
		t.Fatalf("compare primary and secondary after recovery: %v", err)
	}
	var result struct {
		Entries []struct{ Key, Status string } `json:"entries"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, entry := range result.Entries {
		switch entry.Key {
		case kvReplicationManagerKey(latest):
			found = entry.Status == "skipped"
		case kvReplicationManagerKey(deleted):
			t.Fatalf("deleted manager still appeared in reconciliation: %s", entry.Status)
		}
	}
	if !found {
		t.Fatal("latest manager did not match primary")
	}
}

func waitForKVReplicationCondition(t *testing.T, description string, check func(context.Context) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		probe, stop := context.WithTimeout(ctx, time.Second)
		ok := check(probe)
		stop()
		if ok {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", description)
		}
	}
}

func kvReplicationManagerKey(id string) string {
	digest := sha256.Sum256([]byte(id))
	return "agentapi-session-manager-" + hex.EncodeToString(digest[:8])
}
