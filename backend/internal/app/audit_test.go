package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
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
