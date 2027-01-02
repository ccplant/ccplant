package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestNativeStorageRelay(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer parent-key" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Session-Manager-ID") != "" {
			t.Error("wrong upstream credentials")
		}
		switch r.URL.Path {
		case "/api/v1/storages/data/files":
			fmt.Fprint(w, `{"revision":3,"files":[{"path":"skills/sub/a.txt"},{"path":"memory/b.txt","deleted":true},{"path":"private/c.txt"}]}`)
		case "/api/v1/storages/data/files/skills/sub/file name":
			w.WriteHeader(204)
		default:
			t.Error("unexpected upstream path")
			w.WriteHeader(400)
		}
	}))
	defer upstream.Close()
	iso := &isolatedSession{token: "runtime", parent: &sessionsettings.ParentRuntimeConfig{Endpoint: upstream.URL + "/api/v1"}}
	env := map[string]string{"AGENTAPI_KEY": "parent-key", "AGENTAPI_PROXY_ENDPOINT": "https://unused.invalid"}
	cfg := &sessionsettings.SessionSettings{Env: env, Storages: []sessionsettings.StorageAttachment{
		{StorageID: "data", Kind: "object_snapshot", StoragePath: "skills", MountPath: "/home/agentapi/.agents/skills"},
		{StorageID: "data", Kind: "object_snapshot", StoragePath: "memory", MountPath: "/home/agentapi/.memory", ReadOnly: true},
	}}
	require.NoError(t, iso.configureStorage(cfg))
	require.Equal(t, "parent-key", env["AGENTAPI_KEY"])
	token := cfg.Env["AGENTAPI_KEY"]
	require.NotEmpty(t, token)
	require.NotEqual(t, iso.token, token)
	require.Equal(t, isolatedRuntimeEndpoint, cfg.Env["AGENTAPI_PROXY_ENDPOINT"])
	payload, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(payload), "parent-key")
	session := &NativeSession{id: "runner", isolation: iso}
	manager := &NativeSessionManager{isolation: &NativeIsolation{}, sessions: map[string]*NativeSession{"runner": session}, provisionRequests: map[string]*ProvisionRequest{"runner": {}}}
	h := manager.isolatedHandler(session, "rev")
	call := func(method, target, credential string, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("Cookie", "ignored")
		r.Header.Set("X-Session-Manager-ID", "ignored")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, status, w.Code, "%s %s", method, target)
		return w.Body.String()
	}
	const base = "/storages/data/files"
	const file = base + "/skills/sub/file%20name"
	list := call("GET", base+"?include_deleted=true", token, 200)
	require.Contains(t, list, "skills/sub/a.txt")
	require.Contains(t, list, "memory/b.txt")
	require.NotContains(t, list, "private")
	call("PUT", file+"?mode=600", token, 204)
	call("GET", file, token, 204)
	call("DELETE", file, token, 204)
	for _, bad := range []string{"", "runtime", "parent-key", "other-session"} {
		call("GET", file, bad, 403)
	}
	for _, target := range []string{"/storages/other/files/skills/a", base + "/skills2/a", base + "/skills/../private/a", base + "/skills/%2e%2e/private/a", base + "/private/a", base + "?include_deleted=true&extra=yes", file + "?mode=777"} {
		call("GET", target, token, 403)
	}
	call("PUT", base+"/memory/b.txt?mode=600", token, 403)
	call("DELETE", base+"/memory/b.txt", token, 403)
	call("PUT", file+"?mode=7777", token, 403)
	call("POST", file, token, 403)
	delete(manager.provisionRequests, "runner")
	call("GET", file, token, 403)
	require.Equal(t, int32(4), calls.Load())
}

func TestNativeStorageAttachmentScope(t *testing.T) {
	iso := &isolatedSession{parent: &sessionsettings.ParentRuntimeConfig{Endpoint: "https://parent.invalid"}}
	a := sessionsettings.StorageAttachment{StorageID: "data", Kind: "object_snapshot", MountPath: "/home/agentapi/.memory"}
	cfg := &sessionsettings.SessionSettings{Storages: []sessionsettings.StorageAttachment{a}}
	require.Error(t, iso.configureStorage(cfg))
	cfg.Env = map[string]string{"AGENTAPI_KEY": "key"}
	require.NoError(t, iso.configureStorage(cfg))
	for _, p := range strings.Fields("workspace/a session-state/a .ccplant/a .ccplant-storage/a ../a") {
		require.False(t, iso.storage.allows("data", p, false))
	}
	require.True(t, iso.storage.allows("data", "notes/a", true))
	for _, change := range []func(*sessionsettings.StorageAttachment){
		func(a *sessionsettings.StorageAttachment) { a.Managed = true },
		func(a *sessionsettings.StorageAttachment) { a.Kind = "pvc" },
		func(a *sessionsettings.StorageAttachment) { a.MountPath = "/home/agentapi/../other" },
		func(a *sessionsettings.StorageAttachment) { a.StoragePath = "../other" },
		func(a *sessionsettings.StorageAttachment) { a.StoragePath = ".ccplant/private" },
	} {
		invalid := a
		change(&invalid)
		cfg.Storages = []sessionsettings.StorageAttachment{invalid}
		require.Error(t, iso.configureStorage(cfg))
	}
}

func TestNativeStorageBrokerIdentityOnly(t *testing.T) {
	iso := &isolatedSession{parent: &sessionsettings.ParentRuntimeConfig{Endpoint: "https://example.org/api/v1"}}
	cfg := &sessionsettings.SessionSettings{BrokerIdentity: "parent-only", Storages: []sessionsettings.StorageAttachment{{StorageID: "data", Kind: "object_snapshot", StoragePath: "skills", MountPath: "/home/agentapi/.agents/skills"}}}
	require.NoError(t, iso.configureStorage(cfg))
	require.Equal(t, "parent-only", iso.storage.key)
	require.Empty(t, cfg.BrokerIdentity)
	require.NotEmpty(t, cfg.Env["AGENTAPI_KEY"])
	require.NotEqual(t, "parent-only", cfg.Env["AGENTAPI_KEY"])
}
