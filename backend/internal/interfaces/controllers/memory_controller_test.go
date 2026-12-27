package controllers

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
)

func TestMemoryEncryptedScopeAndVersion(t *testing.T) {
	ctx := t.Context()
	raw, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "memory.db"), "")
	require.NoError(t, err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	require.NoError(t, err)
	ring, err := kvstore.NewLocalKeyring("test", map[string]string{"test": base64.StdEncoding.EncodeToString(key)})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(raw, ring)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	ctrl := MemoryController{Repo: repositories.NewMemoryRepository(store, "fixture")}
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetResolvedTeamIDs([]string{"org/red"})
	team := entities.NewServiceAccountUser("team-key", "org/red", entities.MemoryPermissions())
	other := entities.NewUser("other", entities.UserTypeAdmin, "other")
	e := echo.New()
	call := func(actor *entities.User, method, id, query, body, revision string, status int) *httptest.ResponseRecorder {
		t.Helper()
		path := "/memories"
		if id != "" {
			path += "/" + id
		}
		req := httptest.NewRequest(method, path+query, strings.NewReader(body))
		if revision != "" {
			req.Header.Set("If-Match", revision)
		}
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		c.SetParamNames("memoryId")
		c.SetParamValues(id)
		authenticateShareTest(t, c, actor)
		var callErr error
		switch method {
		case "POST":
			callErr = ctrl.Save(c)
		case "GET":
			if id == "" {
				callErr = ctrl.Search(c)
			} else {
				callErr = ctrl.Read(c)
			}
		default:
			callErr = ctrl.Change(c)
		}
		if callErr != nil {
			e.HTTPErrorHandler(callErr, c)
		}
		require.Equal(t, status, rec.Code, "%s %s", method, path)
		return rec
	}
	var row repositories.MemoryVersion
	saved := call(user, "POST", "", "", `{"title":"fixture","scope":"team","team_id":"org/red","content":"sample"}`, "", 201)
	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &row))
	etag := saved.Header().Get("ETag")
	require.NotEmpty(t, etag)
	query := "?scope=team&team_id=org%2Fred"
	call(other, "GET", row.ID, query, "", "", 403)
	call(user, "GET", row.ID, "", "", "", 404)
	call(team, "GET", row.ID, query, "", "", 200)
	result := call(team, "GET", "", query+"&q=SAMPLE", "", "", 200)
	require.Contains(t, result.Body.String(), row.ID)
	require.NotContains(t, result.Body.String(), "sample")
	rec, err := store.Get(ctx, kvstore.KindConfigMap, "fixture", "agentapi-memory-"+row.ID)
	require.NoError(t, err)
	var cm corev1.ConfigMap
	require.NoError(t, json.Unmarshal(rec.Value, &cm))
	legacy := row.Memory
	legacy.ID = "legacy"
	legacy.OwnerID = ""
	data, err := json.Marshal(legacy)
	require.NoError(t, err)
	cm.Data["memory.json"] = string(data)
	cm.Name = "agentapi-memory-legacy"
	rec.Key = cm.Name
	rec.Version = 0
	rec.Value, err = json.Marshal(cm)
	require.NoError(t, err)
	rec, err = store.Create(ctx, rec)
	require.NoError(t, err)
	call(team, "GET", legacy.ID, query, "", "", 200)
	cm.Annotations["agentapi.proxy/team-id"] = "org/other"
	rec.Value, err = json.Marshal(cm)
	require.NoError(t, err)
	_, err = store.Update(ctx, rec)
	require.NoError(t, err)
	call(team, "GET", legacy.ID, query, "", "", 404)
	call(team, "DELETE", row.ID, query, "", "", http.StatusPreconditionRequired)
	call(team, "PUT", row.ID, query, `{"owner_id":"other"}`, etag, 400)
	call(team, "PUT", row.ID, query, `{"content":"updated"}`, etag, 204)
	call(team, "DELETE", row.ID, query, "", etag, 409)
	latest := call(team, "GET", row.ID, query, "", "", 200)
	require.Contains(t, latest.Body.String(), "updated")
	call(team, "DELETE", row.ID, query, "", latest.Header().Get("ETag"), 204)
	call(team, "GET", row.ID, query, "", "", 404)
	_, err = ctrl.Repo.Read(ctx, auth.MemoryGrant{}, auth.MemoryTarget{Scope: "user", ID: row.ID})
	require.ErrorIs(t, err, kvstore.ErrAccessDenied)
}
