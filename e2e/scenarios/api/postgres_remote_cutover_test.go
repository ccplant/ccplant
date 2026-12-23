//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresRemoteCutover(t *testing.T) {
	binary, sqld := os.Getenv("E2E_KV_SERVER_BINARY"), os.Getenv("E2E_BROKER_LIBSQL_BINARY")
	if !filepath.IsAbs(binary) || !filepath.IsAbs(sqld) {
		t.Fatal("set E2E_KV_SERVER_BINARY and E2E_BROKER_LIBSQL_BINARY to absolute executable paths")
	}
	dir := t.TempDir()
	startSQL := func(name string) string {
		addr := brokerFixtureAddress(t)
		startBrokerFixture(t, dir, sqld, nil, "--http-listen-addr", addr, "--db-path", filepath.Join(dir, name))
		waitForBrokerFixture(t, "http://"+addr+"/health")
		return "http://" + addr
	}
	primary := startSQL("source")
	statistics := startSQL("statistics")
	const dimensions = "CREATE TABLE agentapi_session_count_dimensions (pool TEXT NOT NULL, principal_id TEXT NOT NULL, PRIMARY KEY (pool, principal_id))"
	const statuses = `CREATE TABLE agentapi_session_status_events (
event_id TEXT PRIMARY KEY, occurred_at TEXT NOT NULL, session_id TEXT NOT NULL, pool TEXT NOT NULL,
scope TEXT NOT NULL, principal_id TEXT NOT NULL, status TEXT NOT NULL)`
	execCutoverLibSQL(t, primary,
		`CREATE TABLE agentapi_kv (kind TEXT NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL,
version INTEGER NOT NULL, value BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (kind, namespace, key))`,
		`CREATE TABLE agentapi_webhook_deliveries (namespace TEXT NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL,
value BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (namespace, key))`,
		`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i < 600)
INSERT INTO agentapi_webhook_deliveries
SELECT 'cutover', printf('delivery-%04d',i), 1,
CAST(json_object('metadata',json_object('name',printf('delivery-%04d',i),'labels',json_object('agentapi.proxy/webhook-delivery','true'))) AS BLOB),
'2026-01-01T00:00:00Z' FROM seq`,
		`CREATE TABLE agentapi_user_team_mappings (namespace TEXT NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL,
value BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (namespace, key))`,
		`INSERT INTO agentapi_user_team_mappings VALUES ('cutover','mapping',1,
CAST('{"metadata":{"name":"mapping","labels":{"agentapi.proxy/type":"user-team-mapping"}}}' AS BLOB),'2026-01-01T00:00:00Z')`)
	execCutoverLibSQL(t, statistics,
		`CREATE TABLE agentapi_usage_events (event_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, agent_session_id TEXT,
turn_id TEXT, response_id TEXT, user_id TEXT NOT NULL, scope TEXT NOT NULL, team_id TEXT, agent_type TEXT NOT NULL,
provider TEXT, model TEXT NOT NULL, input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, cached_input_tokens INTEGER NOT NULL,
cache_creation_tokens INTEGER NOT NULL, reasoning_tokens INTEGER NOT NULL, occurred_at TEXT NOT NULL, received_at TEXT NOT NULL)`,
		`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i < 600)
INSERT INTO agentapi_usage_events
SELECT date('2026-01-01', '+' || i || ' days'),'session',NULL,NULL,NULL,'principal','user',NULL,'codex',NULL,'model',i,0,0,0,0,
'2026-01-01T00:00:00Z','2026-01-01T00:00:01Z' FROM seq`,
		dimensions,
		"INSERT INTO agentapi_session_count_dimensions VALUES ('pool','principal')",
		statuses,
		"INSERT INTO agentapi_session_status_events VALUES ('status','2026-01-01T00:00:00Z','session','pool','user','principal','running')")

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
	const password = "fixture-cutover-password"
	const token = "fixture-cutover-token"
	const key = "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="
	pgURL := "postgres://ccplant:" + password + "@" + pgAddr + "/postgres?sslmode=disable"
	db, err := sql.Open("pgx", pgURL)
	if err != nil {
		t.Fatal("open isolated PostgreSQL")
	}
	defer func() { _ = db.Close() }()
	waitForKVReplicationCondition(t, "isolated PostgreSQL is ready", func(ctx context.Context) bool {
		return db.PingContext(ctx) == nil
	})

	pgExec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal("execute PostgreSQL fixture SQL")
		}
	}
	count := func(query string, expected int) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(t.Context(), query).Scan(&got); err != nil || got != expected {
			t.Fatalf("PostgreSQL fixture count: got %d, want %d, query succeeded %t", got, expected, err == nil)
		}
	}
	const keyring = `{"cutover":"` + key + `"}`
	migrate := func(destination string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, append([]string{"kv-store", "migrate"}, args...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + dir,
			"AGENTAPI_KV_STORE_PRIMARY_BACKEND=libsql",
			"AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL=" + primary,
			"AGENTAPI_KV_STORE_PRIMARY_AUTH_TOKEN=" + token,
			"AGENTAPI_KV_STORE_SECONDARY_BACKEND=postgres-encrypted",
			"AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL=" + destination,
			"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID=cutover",
			"AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS=" + keyring,
			"AGENTAPI_USAGE_DATABASE_URL=" + statistics,
			"AGENTAPI_SESSION_COUNT_DATABASE_URL=" + statistics,
		}
		output, err := cmd.CombinedOutput()
		result := string(output)
		for _, sensitive := range []string{primary, statistics, destination, password, token, key} {
			if strings.Contains(result, sensitive) {
				t.Fatal("migration command disclosed a configured value")
			}
		}
		return result, err
	}
	for _, tc := range []struct {
		args           []string
		failure, usage bool
	}{
		{[]string{"--help"}, false, true},
		{[]string{"--unknown"}, true, true},
		{[]string{"--mode=database", "--writers-stopped"}, true, false},
	} {
		unreachable := "postgres://ccplant:" + password + "@127.0.0.1:1/postgres?sslmode=disable"
		output, err := migrate(unreachable, tc.args...)
		if (err != nil) != tc.failure || strings.Contains(output, "Usage:") != tc.usage {
			t.Fatalf("unexpected CLI result for %v", tc.args)
		}
	}
	copyArgs := []string{"--mode=database", "--writers-stopped", "--replace-destination"}
	if output, err := migrate(pgURL, copyArgs...); err != nil {
		t.Fatalf("initial remote migration failed: %v\n%s", err, output)
	}
	pgExec(`INSERT INTO agentapi_config_maps (namespace,key,version,value,updated_at)
VALUES ('cutover','existing',1,decode('aa','hex'),now());
ALTER TABLE agentapi_usage_events ADD CONSTRAINT "` + token + `" CHECK (input_tokens <> 1) NOT VALID`)
	output, err := migrate(pgURL, copyArgs...)
	if err == nil || !strings.Contains(output, "check constraint") || strings.Contains(output, "Usage:") {
		t.Fatal("expected a redacted runtime failure during COPY")
	}
	count("SELECT count(*) FROM agentapi_config_maps WHERE key='existing'", 1)
	count("SELECT count(*) FROM agentapi_usage_events", 600)
	pgExec(`ALTER TABLE agentapi_usage_events DROP CONSTRAINT "` + token + `";
CREATE FUNCTION slow_usage_copy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.input_tokens = 1 THEN PERFORM pg_sleep(11); END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER slow_usage_copy BEFORE INSERT ON agentapi_usage_events FOR EACH ROW EXECUTE FUNCTION slow_usage_copy()`)
	start := time.Now()
	if output, err = migrate(pgURL, copyArgs...); err != nil {
		t.Fatalf("slow remote migration failed: %v\n%s", err, output)
	}
	if time.Since(start) < 10*time.Second {
		t.Fatal("the COPY delay did not run")
	}
	count("SELECT count(*) FROM agentapi_config_maps WHERE key='existing'", 0)
	count("SELECT count(*) FROM agentapi_webhook_deliveries", 600)
	count("SELECT count(*) FROM agentapi_user_team_mappings", 1)
	count("SELECT count(*) FROM agentapi_usage_events", 600)
	count("SELECT sum(input_tokens) FROM agentapi_usage_events", 180300)
	count("SELECT count(*) FROM agentapi_session_count_dimensions", 1)
	count("SELECT count(*) FROM agentapi_session_status_events", 1)

	redisAddr := brokerFixtureAddress(t)
	redisHost, redisPort, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	startBrokerFixture(t, dir, "redis-server", nil, "--bind", redisHost, "--port", redisPort, "--save", "", "--appendonly", "no")
	waitForBrokerRedis(t, redisAddr)
	apiAddr, metricsAddr := brokerFixtureAddress(t), brokerFixtureAddress(t)
	_, apiPort, _ := net.SplitHostPort(apiAddr)
	_, metricsPort, _ := net.SplitHostPort(metricsAddr)
	adminKey := uuid.NewString()
	startBrokerFixture(t, dir, binary, []string{
		"AGENTAPI_KV_STORE_NAMESPACE=cutover",
		"AGENTAPI_KV_STORE_PRIMARY_BACKEND=postgres-encrypted",
		"AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL=" + pgURL,
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID=cutover",
		"AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS=" + keyring,
		"AGENTAPI_SESSION_COUNT_ENABLED=true",
		"AGENTAPI_SESSION_COUNT_BACKEND=postgres",
		"AGENTAPI_SESSION_COUNT_DATABASE_URL=" + pgURL,
		"AGENTAPI_REDIS_ADDR=" + redisAddr,
		"AGENTAPI_SCHEDULE_WORKER_ENABLED=false",
		"AGENTAPI_AUTH_ADMIN_KEY=" + adminKey,
	}, "--port", apiPort, "--metrics-port", metricsPort)
	base := "http://" + apiAddr
	waitForBrokerFixture(t, base+"/health")
	t.Setenv("E2E_TARGET_API_URL", base)
	t.Setenv("E2E_AUTH_TYPE", "api-key")
	t.Setenv("E2E_AUTH_VALUE", adminKey)
	c := client(t)
	var created struct {
		Manager struct{ ID string } `json:"manager"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens",
		map[string]string{"name": "postgres-cutover", "scope": "user"}, &created, http.StatusCreated)
	if created.Manager.ID == "" {
		t.Fatal("API returned no manager ID")
	}
	request(t, c, http.MethodGet, "/session-managers/"+created.Manager.ID, nil, nil, http.StatusOK)
	count("SELECT count(*) FROM agentapi_session_managers WHERE namespace='cutover'", 1)
	request(t, c, http.MethodDelete, "/session-managers/"+created.Manager.ID, nil, nil, http.StatusNoContent)
}

func execCutoverLibSQL(t *testing.T, endpoint string, statements ...string) {
	t.Helper()
	type request struct {
		Type      string            `json:"type"`
		Statement map[string]string `json:"stmt,omitempty"`
	}
	requests := make([]request, 0, len(statements)+1)
	for _, statement := range statements {
		requests = append(requests, request{Type: "execute", Statement: map[string]string{"sql": statement}})
	}
	requests = append(requests, request{Type: "close"})
	body, err := json.Marshal(map[string]any{"requests": requests})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint+"/v2/pipeline", bytes.NewReader(body))
	if err != nil {
		t.Fatal("build libSQL fixture request")
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("send libSQL fixture request")
	}
	defer func() { _ = response.Body.Close() }()
	var result struct {
		Results []struct {
			Type  string `json:"type"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"results"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); response.StatusCode != http.StatusOK || err != nil || len(result.Results) != len(requests) {
		t.Fatalf("libSQL fixture returned HTTP %d with %d results", response.StatusCode, len(result.Results))
	}
	for i, item := range result.Results {
		if item.Type != "ok" {
			t.Fatalf("libSQL fixture statement %d failed: %s", i+1, item.Error.Message)
		}
	}
}
