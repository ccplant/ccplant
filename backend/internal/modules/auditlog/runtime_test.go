package auditlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
	"k8s.io/client-go/kubernetes/fake"
)

type auditRoutes struct {
	repositories.SessionRouteRepository
	route  repositories.SessionRoute
	change bool
	reads  int
}

func (a *auditRoutes) Get(context.Context, string) (*repositories.SessionRoute, error) {
	a.reads++
	r := a.route
	if a.change && a.reads > 1 {
		r.Generation++
	}
	return &r, nil
}
func TestAuditRuntimeFencesReplacement(t *testing.T) {
	s := NewStore(kvstore.NewKubernetesStore(fake.NewClientset()), "fixture")
	sid := uuid.NewString()
	route := repositories.SessionRoute{SessionID: sid, ManagerID: "fixture", Generation: 3, Transport: repositories.SessionRouteTransportDirectRuntime, RuntimeTokenHash: fmt.Sprintf("%x", sha256.Sum256([]byte("fixture"))), Scope: "team", TeamID: "group", UserID: "actor"}
	for _, tc := range []struct {
		name, session, scope, token string
		change                      bool
		want                        int
	}{
		{"allowed", sid, "team", "fixture", false, 204},
		{"bad proof", sid, "team", "invalid", false, 401},
		{"no owner", sid, "", "fixture", false, 403},
		{"unknown owner", sid, "invalid", "fixture", false, 403},
		{"mismatched team", sid, "user", "fixture", false, 403},
		{"another session", uuid.NewString(), "team", "fixture", false, 409},
		{"replaced", sid, "team", "fixture", true, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &auditRoutes{route: route, change: tc.change}
			r.route.Scope = tc.scope
			e := echo.New()
			s.Register(e, r, nil)
			id := uuid.NewString()
			body, err := json.Marshal(executorproxy.AuditEvent{ID: id, StartedAt: time.Now(), Directory: "/fixture", Args: []string{"private"}})
			require.NoError(t, err)
			req := httptest.NewRequest("POST", "/internal/session-runtime/"+tc.session+"/executor-audit-events?generation=3", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, tc.want, rec.Code)
			ctx := adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditExecutorRead)
			g, err := authorize(ctx, s, executorDetail{tc.session, id})
			require.NoError(t, err)
			got, err := s.getExecutor(ctx, g)
			if tc.want != 204 {
				require.ErrorIs(t, err, kvstore.ErrNotFound)
				return
			}
			require.NoError(t, err)
			require.Empty(t, got.Executor.Args)
			require.Empty(t, got.Executor.Directory)
			ctx = adminRequest(t, entities.PermissionAdmin, entities.PermissionAuditExecutorList, entities.PermissionAuditSensitive)
			list, err := authorize(ctx, s, sessionList{tc.session})
			require.NoError(t, err)
			events, err := s.listExecutor(ctx, list)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.Equal(t, "group", events[0].Owner)
			require.Equal(t, []string{"private"}, events[0].Executor.Args)
		})
	}
}
