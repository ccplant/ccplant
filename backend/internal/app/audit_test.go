package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/auditlog"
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
			e.Pre(auditAPIRequests(store, auditIPExtractor("10.20.0.0/24")))
			e.GET("/objects/:id", func(echo.Context) error { return echo.ErrForbidden })
			req := httptest.NewRequest(http.MethodGet, "/objects/private-id?token=sensitive", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set(echo.HeaderXForwardedFor, tc.forwarded)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusForbidden, rec.Code)
			event, err := store.Get(t.Context(), rec.Header().Get("X-Audit-Event-ID"))
			require.NoError(t, err)
			require.Equal(t, &auditlog.APIRequest{
				Method: http.MethodGet, Status: http.StatusForbidden, Route: "/objects/:id", IP: tc.wantIP,
			}, event.API)
		})
	}
}

func TestAPIRequestAuditDefaultsAndOverrides(t *testing.T) {
	originalVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = originalVersion })
	for _, tc := range []struct {
		name, version, disabled string
		enabled                 bool
	}{
		{"regular default", "v1.0.0", "", true},
		{"regular opt-out", "v1.0.0", "1", false},
		{"preview default", "preview.pr-1.head", "", false},
		{"manual preview opt-in", "preview.manual-test.head", "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buildinfo.Version = tc.version
			t.Setenv("AGENTAPI_API_AUDIT_DISABLED", tc.disabled)
			require.Equal(t, tc.enabled, apiRequestAuditEnabled())
		})
	}
}

func TestAuditAPIRequestsSkipsOnlyEmptyInternalPolls(t *testing.T) {
	const pollRoute = "/internal/session-control/:sessionId/commands"
	const pollPath = "/internal/session-control/test/commands"
	for _, tc := range []struct {
		name, method, route, path string
		status                    int
		skip                      bool
	}{
		{"empty poll", http.MethodGet, pollRoute, pollPath, http.StatusNoContent, true},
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
			e.Pre(auditAPIRequests(store, echo.ExtractIPDirect()))
			e.Add(tc.method, tc.route, func(c echo.Context) error { return c.NoContent(tc.status) })

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			require.Equal(t, tc.status, rec.Code)
			events, _, err := store.ListPage(t.Context(), "", 25)
			require.NoError(t, err)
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
