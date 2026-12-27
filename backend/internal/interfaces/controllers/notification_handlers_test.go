package controllers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type contextNotificationManager struct {
	session entities.Session
	err     error
}

func (m *contextNotificationManager) GetSessionContext(context.Context, string) (entities.Session, error) {
	return m.session, m.err
}
func (m *contextNotificationManager) GetSession(string) entities.Session { return m.session }
func (m *contextNotificationManager) ListSessions(entities.SessionFilter) []entities.Session {
	return nil
}
func (m *contextNotificationManager) CreateSession(context.Context, string, *entities.RunServerRequest, []byte) (entities.Session, error) {
	return nil, nil
}
func (m *contextNotificationManager) DeleteSession(string) error                        { return nil }
func (m *contextNotificationManager) SendMessage(context.Context, string, string) error { return nil }
func (m *contextNotificationManager) StopAgent(context.Context, string) error           { return nil }
func (m *contextNotificationManager) GetMessages(context.Context, string) ([]repositories.Message, error) {
	return nil, nil
}
func (m *contextNotificationManager) Shutdown(time.Duration) error { return nil }

type notificationRouteRepository struct {
	route *repositories.SessionRoute
	err   error
}

func (r *notificationRouteRepository) Save(context.Context, *repositories.SessionRoute) error {
	return nil
}
func (r *notificationRouteRepository) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return r.route, r.err
}
func (r *notificationRouteRepository) List(context.Context, string) ([]*repositories.SessionRoute, error) {
	return nil, nil
}
func (r *notificationRouteRepository) Delete(context.Context, string) error { return nil }

func TestResolveNotificationSessionFallsBackToDurableRoute(t *testing.T) {
	handler := NewNotificationHandlers(nil,
		&contextNotificationManager{err: errors.New("manager unavailable")},
		&notificationRouteRepository{route: &repositories.SessionRoute{
			SessionID: "public-id", UserID: "owner", Scope: string(entities.ScopeUser), InitialMessage: "task",
		}},
	)

	session, err := handler.resolveNotificationSession(context.Background(), "public-id")
	require.NoError(t, err)
	require.Equal(t, "public-id", session.ID)
	require.Equal(t, "owner", session.UserID)
	require.Equal(t, "task", session.InitialMessage)
}

func TestResolveNotificationSessionPreservesLookupFailure(t *testing.T) {
	handler := NewNotificationHandlers(nil,
		&contextNotificationManager{err: errors.New("manager unavailable")},
		&notificationRouteRepository{},
	)

	session, err := handler.resolveNotificationSession(context.Background(), "missing")
	require.Nil(t, session)
	require.ErrorContains(t, err, "manager unavailable")
}

func TestResolveNotificationSessionPreservesRouteFailure(t *testing.T) {
	handler := NewNotificationHandlers(nil, &contextNotificationManager{},
		&notificationRouteRepository{err: errors.New("route store unavailable")},
	)

	session, err := handler.resolveNotificationSession(context.Background(), "missing")
	require.Nil(t, session)
	require.ErrorContains(t, err, "route store unavailable")
}

type notificationIncarnation struct {
	entities.Session
	start time.Time
}

func (s notificationIncarnation) ID() string                    { return "id" }
func (s notificationIncarnation) UserID() string                { return "owner" }
func (s notificationIncarnation) TeamID() string                { return "" }
func (s notificationIncarnation) Scope() entities.ResourceScope { return entities.ScopeUser }
func (s notificationIncarnation) Description() string           { return "same" }
func (s notificationIncarnation) StartedAt() time.Time          { return s.start }

func TestNotificationSessionReplacement(t *testing.T) {
	ctx := context.Background()
	local := notificationIncarnation{start: time.Unix(10, 0)}
	manager := &contextNotificationManager{session: local}
	routes := &notificationRouteRepository{}
	h := NewNotificationHandlers(nil, manager, routes)
	snapshot := func() func() bool {
		s, err := h.resolveNotificationSession(ctx, "id")
		require.NoError(t, err)
		require.NotNil(t, s)
		current := h.sameSession(ctx, *s)
		require.True(t, current())
		return current
	}
	current := snapshot()
	local.start = local.start.Add(time.Second)
	manager.session = local
	require.False(t, current())
	current = snapshot()
	original := repositories.SessionRoute{SessionID: "id", UserID: "owner", Scope: string(entities.ScopeUser), InitialMessage: "same", StartedAt: local.start, AllocationID: "a", Generation: 1}
	routes.route = &original
	require.False(t, current())
	current = snapshot()
	for _, change := range []func(*repositories.SessionRoute){
		func(r *repositories.SessionRoute) { r.Generation++ },
		func(r *repositories.SessionRoute) { r.AllocationID = "b" },
		func(r *repositories.SessionRoute) { r.StartedAt = r.StartedAt.Add(time.Second) },
		func(r *repositories.SessionRoute) { r.DeletionRequestID = "delete" },
	} {
		next := original
		change(&next)
		routes.route = &next
		require.False(t, current())
	}
	routes.route = nil
	require.False(t, current())
}
