package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/auditlog"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAuditAPIRequestsRecordsErrorAndTrustedClientIP(t *testing.T) {
	for _, tc := range []struct {
		name, peer, forwarded, wantIP string
	}{
		{"trusted proxy", "10.20.0.2:1234", "203.0.113.9, 198.51.100.7, 10.20.0.1", "198.51.100.7"},
		{"untrusted peer", "192.0.2.3:1234", "203.0.113.9", "192.0.2.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := auditlog.NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "audit")
			e := echo.New()
			e.Pre(store.APIRequests(auditIPExtractor("10.20.0.0/24")))
			e.GET("/objects/:id", func(echo.Context) error { return echo.ErrForbidden })
			req := httptest.NewRequest(http.MethodGet, "/objects/private-id?token=sensitive", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set(echo.HeaderXForwardedFor, tc.forwarded)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusForbidden, rec.Code)
			var event auditlog.Event
			readAudit(t, store, "/"+rec.Header().Get("X-Audit-Event-ID"), &event)
			require.Equal(t, &auditlog.APIRequest{
				Method: http.MethodGet, Status: http.StatusForbidden, Route: "/objects/:id", IP: tc.wantIP,
			}, event.API)
		})
	}
}

func TestAPIRequestAuditCanBeDisabled(t *testing.T) {
	t.Setenv("AGENTAPI_API_AUDIT_DISABLED", "1")
	require.False(t, apiRequestAuditEnabled())
}

func TestAuditAPIRequestsSkipsOnlyEmptyInternalPolls(t *testing.T) {
	const pollRoute = "/internal/session-control/:sessionId/commands"
	const pollPath = "/internal/session-control/test/commands"
	const current = "/internal/external-session-manager/control/commands"
	const legacy = "/internal/external-session-managers/:managerId/control/commands"
	const legacyPath = "/internal/external-session-managers/test/control/commands"
	for _, tc := range []struct {
		name, method, route, path string
		status                    int
		skip                      bool
	}{
		{"empty poll", http.MethodGet, pollRoute, pollPath, http.StatusNoContent, true},
		{"manager idle", http.MethodGet, current, current, http.StatusNoContent, true},
		{"legacy manager idle", http.MethodGet, legacy, legacyPath, http.StatusNoContent, true},
		{"manager denied", http.MethodGet, current, current, http.StatusUnauthorized, false},
		{"legacy manager denied", http.MethodGet, legacy, legacyPath, http.StatusUnauthorized, false},
		{"work returned", http.MethodGet, pollRoute, pollPath, http.StatusOK, false},
		{"authentication failed", http.MethodGet, pollRoute, pollPath, http.StatusUnauthorized, false},
		{"poll failed", http.MethodGet, pollRoute, pollPath, http.StatusServiceUnavailable, false},
		{"other method", http.MethodPost, pollRoute, pollPath, http.StatusNoContent, false},
		{"internal mutation", http.MethodPost, "/internal/session-control/:sessionId/events", "/internal/session-control/test/events", http.StatusNoContent, false},
		{"public poll", http.MethodGet, "/sessions/status/wait", "/sessions/status/wait", http.StatusNoContent, false},
		{"empty Slack claim", http.MethodPost, "/internal/slack-worker/deliveries/claim", "/internal/slack-worker/deliveries/claim", http.StatusNoContent, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := auditlog.NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "audit")
			e := echo.New()
			e.Pre(store.APIRequests(echo.ExtractIPDirect()))
			e.Add(tc.method, tc.route, func(c echo.Context) error { return c.NoContent(tc.status) })

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			require.Equal(t, tc.status, rec.Code)
			var result struct{ Events []auditlog.Event }
			readAudit(t, store, "", &result)
			events := result.Events
			id := rec.Header().Get("X-Audit-Event-ID")
			if tc.skip {
				require.Empty(t, id)
				require.Empty(t, events)
				return
			}

			require.NotEmpty(t, id)
			require.Len(t, events, 1)
			require.Equal(t, id, events[0].ID)
			require.Equal(t, tc.status, events[0].API.Status)
			require.Equal(t, tc.route, events[0].API.Route)
		})
	}
}

type auditAuth struct{ services.AuthService }

func (auditAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	u := entities.NewUser("fixture", entities.UserTypeRegular, "fixture")
	u.SetPermissions([]entities.Permission{entities.PermissionAdmin})
	return u, nil
}
func readAudit(t *testing.T, s *auditlog.Store, path string, out any) {
	t.Helper()
	e := echo.New()
	e.Use(auth.AuthMiddleware(&config.Config{}, auditAuth{}))
	s.Register(e, nil, nil)
	req := httptest.NewRequest("GET", "/admin/audit-events"+path, nil)
	req.Header.Set("X-API-Key", "fixture")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), out))
}
