//go:build e2e

package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func userFileToken(t *testing.T, owner *apitest.Client, team string, permissions ...string) (*apitest.Client, string) {
	t.Helper()
	body := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions, "expires_at": time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)}
	if team != "" {
		body["scope"] = "team"
		body["team_id"] = team
	}
	var token tokenStateCreateResponse
	request(t, owner, http.MethodPost, "/api-tokens", body, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("missing token")
	}
	path := "/api-tokens/" + url.PathEscape(token.Token.ID)
	cleanupAuthorizationResource(t, owner, path)
	return owner.WithBearer(token.PlaintextToken), path
}

func createUserFile(t *testing.T, owner, writer *apitest.Client, path, value string) string {
	t.Helper()
	var file map[string]any
	request(t, writer, http.MethodPost, "/files", map[string]string{"name": apitest.UniqueName(), "path": path, "content": value, "permissions": "0600"}, &file, http.StatusCreated)
	id, _ := file["id"].(string)
	if id == "" {
		t.Fatal("missing file id")
	}
	target := "/files/" + url.PathEscape(id)
	t.Cleanup(func() { request(t, owner, http.MethodDelete, target, nil, nil, http.StatusOK, http.StatusNotFound) })
	if _, leaked := file["content"]; leaked || file["has_content"] != true {
		t.Fatal("invalid file metadata")
	}
	return target
}

type userFileTransport struct{ etag string }

func (tr *userFileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPut || req.Method == http.MethodDelete {
		req.Header.Set("If-Match", tr.etag)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && req.Method == http.MethodGet {
		tr.etag = resp.Header.Get("ETag")
	}
	return resp, err
}

func TestUserFilePermissions(t *testing.T) {
	owner := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	generic, _ := userFileToken(t, owner, "", "session:read", "session:create")
	perms := []string{"user_file:create", "user_file:read", "user_file:list", "user_file:update", "user_file:delete", "user_file:use"}
	writer, revoke := userFileToken(t, owner, "", perms...)
	service, _ := userFileToken(t, owner, team.ID, perms...)
	list, _ := userFileToken(t, owner, "", "user_file:list")
	marker := apitest.UniqueName()
	target := createUserFile(t, owner, writer, "/home/agentapi/."+apitest.UniqueName(), marker)
	for _, restricted := range []*apitest.Client{generic, service} {
		request(t, restricted, http.MethodGet, "/files", nil, nil, http.StatusForbidden)
		request(t, restricted, http.MethodPost, "/files", map[string]string{"path": "/home/agentapi/." + apitest.UniqueName()}, nil, http.StatusForbidden)
		request(t, restricted, http.MethodGet, target, nil, nil, http.StatusForbidden)
		request(t, restricted, http.MethodPut, target, map[string]string{"name": "blocked"}, nil, http.StatusForbidden)
		request(t, restricted, http.MethodDelete, target, nil, nil, http.StatusForbidden)
	}
	var raw json.RawMessage
	request(t, list, http.MethodGet, "/files", nil, &raw, http.StatusOK)
	if strings.Contains(string(raw), marker) || !strings.Contains(string(raw), strings.TrimPrefix(target, "/files/")) {
		t.Fatal("invalid file list")
	}
	request(t, list, http.MethodGet, target, nil, nil, http.StatusForbidden)
	tr := &userFileTransport{}
	httpClient := *writer.HTTP
	httpClient.Transport = tr
	writer.HTTP = &httpClient
	request(t, writer, http.MethodGet, target, nil, &raw, http.StatusOK)
	if tr.etag == "" || strings.Contains(string(raw), marker) {
		t.Fatal("missing ETag or exposed file content")
	}
	patch := map[string]string{"name": apitest.UniqueName()}
	request(t, writer, http.MethodPut, target, patch, &raw, http.StatusOK)
	if strings.Contains(string(raw), marker) || !strings.Contains(string(raw), `"has_content":true`) {
		t.Fatal("invalid update response")
	}
	request(t, writer, http.MethodPut, target, patch, nil, http.StatusConflict)
	request(t, writer, http.MethodDelete, target, nil, nil, http.StatusConflict)
	request(t, writer, http.MethodGet, target, nil, nil, http.StatusOK)
	request(t, writer, http.MethodDelete, target, nil, nil, http.StatusOK)
	request(t, writer, http.MethodGet, target, nil, nil, http.StatusNotFound)
	request(t, owner, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, writer, http.MethodGet, "/files", nil, nil, http.StatusUnauthorized)
}

func TestUserFileSessionUse(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("requires live session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("pool required")
	}
	owner := client(t)
	name := apitest.UniqueName()
	path := "/home/agentapi/." + name
	value := apitest.UniqueName()
	createUserFile(t, owner, owner, path, value)
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprintf("use=%t", allow), func(t *testing.T) {
			perms := []string{"session:start", "session:read", "session_profile:read", "session_pool:use"}
			check := "test ! -e " + path
			if allow {
				perms = append(perms, "user_file:use")
				check = fmt.Sprintf("test \"$(sha256sum %s | cut -d' ' -f1)\" = %x", path, sha256.Sum256([]byte(value)))
			}
			starter, _ := userFileToken(t, owner, "", perms...)
			request(t, starter, http.MethodGet, "/files", nil, nil, http.StatusForbidden)
			wrapper := check + " || exit 31; for attempt in $(seq 1 90); do if ccplant client consume-secret >/dev/null 2>&1; then exec {{ .Command }}; fi; sleep 2; done; exit 32"
			var profile struct {
				ID string `json:"id"`
			}
			request(t, owner, http.MethodPost, "/session-profiles", map[string]any{"name": apitest.UniqueName(), "scope": "user", "config": map[string]any{"pool": pool, "command_wrapper_template": wrapper, "params": map[string]string{"agent_type": "codex-acp", "session_ttl": "10m"}}}, &profile, http.StatusCreated)
			if profile.ID == "" {
				t.Fatal("missing profile")
			}
			cleanupAuthorizationResource(t, owner, "/session-profiles/"+url.PathEscape(profile.ID))
			var started struct {
				ID string `json:"session_id"`
			}
			request(t, starter, http.MethodPost, "/start", map[string]any{"scope": "user", "session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": name}, "params": map[string]string{"pool": pool, "agent_type": "codex-acp", "session_ttl": "10m"}}, &started, http.StatusOK, http.StatusAccepted, http.StatusCreated)
			if started.ID == "" {
				t.Fatal("missing session")
			}
			session := "/sessions/" + url.PathEscape(started.ID)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := owner.Do(ctx, http.MethodDelete, session, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
					t.Errorf("session cleanup: %v", err)
				}
			})
			var proof struct {
				ID string `json:"secret_id"`
			}
			request(t, owner, http.MethodPost, session+"/secrets", map[string]any{"value": apitest.UniqueName(), "expires_in_seconds": 300}, &proof, http.StatusCreated)
			if proof.ID == "" {
				t.Fatal("missing verification secret")
			}
			waitForSecretConsumed(t, owner, started.ID, proof.ID, 4*time.Minute)
		})
	}
}
