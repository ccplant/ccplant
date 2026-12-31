//go:build e2e

package api_test

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"maps"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestSessionShareExpiry(t *testing.T) {
	// The settings API no longer issues expiring links. Seed only the
	// disposable server's database and observe its real 15-minute ticker.
	_, path := githubFixtureServer(t)
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const shares = `{"shares":{
		"old":{"token":"old","session_id":"s1","expires_at":"2000-01-01T00:00:00Z"},
		"live":{"token":"live","session_id":"s2","expires_at":"2099-01-01T00:00:00Z"},
		"forever":{"token":"forever","session_id":"s3"}},
		"session_to_token":{"s1":"old","s2":"live","s3":"forever"}}`
	_, err = db.Exec(`INSERT INTO agentapi_share_secrets(namespace,key,version,value,updated_at,metadata)
		VALUES ('default','agentapi-session-shares',1,
		CAST(json_object('data',json_object('shares.json',?)) AS BLOB),?,
		'{"format":"agentapi-kv-metadata/v1","labels":{"agentapi.proxy/share-secret":"true"}}')`,
		base64.StdEncoding.EncodeToString([]byte(shares)), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(16 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
		var value []byte
		err := db.QueryRow(`SELECT value FROM agentapi_share_secrets
			WHERE namespace='default' AND key='agentapi-session-shares' AND version>1`).Scan(&value)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var secret struct{ Data map[string][]byte }
		if err := json.Unmarshal(value, &secret); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Shares map[string]struct {
				SessionID string `json:"session_id"`
			}
			Index map[string]string `json:"session_to_token"`
		}
		if err := json.Unmarshal(secret.Data["shares.json"], &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Shares) != 2 || got.Shares["live"].SessionID != "s2" || got.Shares["forever"].SessionID != "s3" ||
			!maps.Equal(got.Index, map[string]string{"s2": "live", "s3": "forever"}) {
			t.Fatal("cleanup did not preserve exactly the active and permanent shares and their index entries")
		}
		return
	}
	t.Fatal("periodic cleanup did not update the share secret within 16 minutes")
}
