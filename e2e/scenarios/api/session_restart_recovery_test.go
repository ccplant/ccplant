//go:build e2e

package api_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Model the durable boundary left by a killed API worker. Only seed the private
// fixture before the first status request. All recovery goes through the API.
func TestSessionRestartRecovery(t *testing.T) {
	fixture, path := githubFixtureServer(t)
	owner := fixture.WithBearer("gho_fixture_admin")
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.ID == "" {
		t.Fatal("missing fixture principal")
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		phase, want string
		live        bool
	}{
		{"waiting_idle", "ready", false}, {"pausing", "failed", false}, {"restarting", "failed", false}, {"paused", "paused", false}, {"restarting", "restarting", true},
	} {
		t.Run(tc.phase+"-to-"+tc.want, func(t *testing.T) {
			id := "restart-" + tc.phase + "-" + tc.want
			digest := sha256.Sum256([]byte(id))
			key := fmt.Sprintf("agentapi-session-configuration-%x", digest[:8])
			expiry := time.Now().Add(-time.Minute)
			if tc.live {
				expiry = time.Now().Add(time.Hour)
			}
			raw, err := json.Marshal(map[string]any{"session_id": id, "user_id": user.ID, "scope": "user", "revision": 8, "previous_phase": "ready", "phase": tc.phase, "request_id": "original", "operation_owner": "lost-worker", "operation_generation": 4, "operation_expires_at": expiry, "updated_at": time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec(`INSERT INTO agentapi_session_configurations(namespace,key,version,value,updated_at,metadata)
 VALUES ('default',?,1,CAST(json_object('metadata',json_object('labels',json_object('agentapi.proxy/session-runner-resource','configuration')),'data',json_object('resource.json',?)) AS BLOB),?,
 '{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/session-runner-resource":"configuration"}}')`, key, base64.StdEncoding.EncodeToString(raw), time.Now().UTC().Format(time.RFC3339Nano))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				var status restartStatus
				request(t, owner, http.MethodGet, "/sessions/"+id+"/restart", nil, &status, http.StatusOK)
				if status.Phase != tc.want || status.RequestID != "original" || status.Revision != 8 || (status.Error != "") != (tc.want == "failed" || tc.phase == "waiting_idle") {
					t.Fatalf("unexpected recovery result %+v", status)
				}
			}
			var version int
			if err := db.QueryRow("SELECT version FROM agentapi_session_configurations WHERE key=?", key).Scan(&version); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.want == "failed" || tc.phase == "waiting_idle" {
				want = 3
			}
			if version != want {
				t.Fatalf("configuration version %d, want %d after two reads", version, want)
			}
		})
	}
}
