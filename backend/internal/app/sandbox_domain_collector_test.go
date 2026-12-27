package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type collectorSessionManager struct {
	portrepos.SessionManager
	sessions []entities.Session
	err      error
}

func (m *collectorSessionManager) GetSession(id string) entities.Session {
	for _, session := range m.sessions {
		if session.ID() == id {
			return session
		}
	}
	return nil
}

func (m *collectorSessionManager) ListSessions(entities.SessionFilter) []entities.Session {
	return m.sessions
}
func (m *collectorSessionManager) ListSessionsContext(context.Context, entities.SessionFilter) ([]entities.Session, error) {
	return m.sessions, m.err
}

type collectorDomainReader struct {
	mu      sync.Mutex
	results map[string]*portrepos.SandboxDomains
	calls   []string
}

func (r *collectorDomainReader) GetSessionSandboxDomains(_ context.Context, id string) (*portrepos.SandboxDomains, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, id)
	return r.results[id], nil
}

type collectorDomainRepository struct {
	mu     sync.Mutex
	merges map[string]*portrepos.SandboxDomainData
}

func (r *collectorDomainRepository) Get(context.Context, string, auth.SandboxPolicyDomainsReadGrant) (*portrepos.SandboxDomainData, error) {
	return nil, nil
}
func (r *collectorDomainRepository) AuthorizeCollection(ctx context.Context, source auth.SandboxDomainSource) (auth.SandboxDomainCollectGrant, error) {
	policy := entities.NewSandboxPolicy(source.PolicyID, "test", "", nil, nil, entities.ScopeUser, "user", "")
	policy.SetCreatedAt(time.Time{})
	policy.SetUpdatedAt(time.Time{})
	source.Runtime.CreatedAt = source.Runtime.CreatedAt.UTC()
	grant, allowed := auth.AuthorizeSandboxDomainCollection(ctx, source, policy)
	if !allowed {
		return grant, portrepos.ErrSandboxDomainTargetChanged
	}
	return grant, nil
}
func (r *collectorDomainRepository) MergeObserved(_ context.Context, policy string, at time.Time, grants []auth.SandboxDomainMergeGrant) (*portrepos.SandboxDomainData, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := &portrepos.SandboxDomainData{UpdatedAt: at}
	for _, grant := range grants {
		a, d := grant.Observations()
		data.Allowed = append(data.Allowed, a...)
		data.Denied = append(data.Denied, d...)
	}
	slices.Sort(data.Allowed)
	slices.Sort(data.Denied)
	data.Denied = slices.Compact(data.Denied)
	r.merges[policy] = data
	return data, nil
}
func (r *collectorDomainRepository) ReplaceIgnored(context.Context, string, []string, time.Time, auth.SandboxPolicyDomainsReplaceIgnoredGrant) (*portrepos.SandboxDomainData, error) {
	return nil, nil
}
func (r *collectorDomainRepository) DeletePolicy(context.Context, string, auth.SandboxPolicyDomainsCleanupGrant) error {
	return nil
}

type collectorSession struct {
	id      string
	runtime portrepos.SessionSandboxRuntime
	known   bool
}

func (s collectorSession) ID() string                    { return s.id }
func (s collectorSession) Addr() string                  { return "" }
func (s collectorSession) UserID() string                { return "user" }
func (s collectorSession) Scope() entities.ResourceScope { return entities.ScopeUser }
func (s collectorSession) TeamID() string                { return "" }
func (s collectorSession) Tags() map[string]string       { return nil }
func (s collectorSession) Status() string                { return "active" }
func (s collectorSession) StartedAt() time.Time          { return time.Unix(10, 0).UTC() }
func (s collectorSession) UpdatedAt() time.Time          { return time.Time{} }
func (s collectorSession) LastMessageAt() time.Time      { return time.Time{} }
func (s collectorSession) Description() string           { return "" }
func (s collectorSession) Cancel()                       {}
func (s collectorSession) SandboxRuntime() (portrepos.SessionSandboxRuntime, bool) {
	return s.runtime, s.known
}

func TestSandboxDomainCollectorCollectsRemoteRuntimeAndMergesByPolicy(t *testing.T) {
	manager := &collectorSessionManager{sessions: []entities.Session{
		collectorSession{id: "session-1", runtime: portrepos.SessionSandboxRuntime{Enabled: true, CountMode: true, PolicyID: "policy-1"}, known: true},
		collectorSession{id: "session-2", runtime: portrepos.SessionSandboxRuntime{Enabled: true, PolicyID: "policy-1"}, known: true},
		collectorSession{id: "policyless", runtime: portrepos.SessionSandboxRuntime{Enabled: true, CountMode: true}, known: true},
	}}
	reader := &collectorDomainReader{results: map[string]*portrepos.SandboxDomains{
		"session-1": {Allowed: []string{"allowed.example"}, Denied: []string{"denied.example"}},
		"session-2": {Allowed: []string{"second.example"}, Denied: []string{"denied.example"}},
	}}
	repo := &collectorDomainRepository{merges: make(map[string]*portrepos.SandboxDomainData)}
	newSandboxDomainCollector(manager, reader, repo, time.Minute).collect(context.Background())

	require.ElementsMatch(t, []string{"session-1", "session-2"}, reader.calls)
	require.Equal(t, []string{"allowed.example", "second.example"}, repo.merges["policy-1"].Allowed)
	require.Equal(t, []string{"denied.example"}, repo.merges["policy-1"].Denied)
}

func TestSandboxDomainCollectorPreservesListErrors(t *testing.T) {
	manager := &collectorSessionManager{err: errors.New("manager unavailable")}
	reader := &collectorDomainReader{results: make(map[string]*portrepos.SandboxDomains)}
	repo := &collectorDomainRepository{merges: make(map[string]*portrepos.SandboxDomainData)}
	newSandboxDomainCollector(manager, reader, repo, time.Minute).collect(context.Background())
	require.Empty(t, reader.calls)
	require.Empty(t, repo.merges)
}

type routedCollectorRoutes struct{ routes []*portrepos.SessionRoute }

func (r *routedCollectorRoutes) Save(context.Context, *portrepos.SessionRoute) error { return nil }
func (r *routedCollectorRoutes) Get(_ context.Context, id string) (*portrepos.SessionRoute, error) {
	for _, route := range r.routes {
		if route.SessionID == id {
			return route, nil
		}
	}
	return nil, nil
}
func (r *routedCollectorRoutes) List(context.Context, string) ([]*portrepos.SessionRoute, error) {
	return r.routes, nil
}
func (r *routedCollectorRoutes) Delete(context.Context, string) error { return nil }

type routedCollectorTunnel struct{ calls []string }

func (*routedCollectorTunnel) IsConnected(context.Context, string) bool { return true }
func (t *routedCollectorTunnel) Do(_ context.Context, managerID, sessionID, remoteID string, req *http.Request) (*http.Response, error) {
	t.calls = append(t.calls, strings.Join([]string{managerID, sessionID, remoteID, req.URL.Path}, ":"))
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"allowed":[],"denied":["audit.example"]}`))}, nil
}

func TestRoutedSandboxDomainCollectorUsesDurableRoutePolicy(t *testing.T) {
	routes := &routedCollectorRoutes{routes: []*portrepos.SessionRoute{
		{Transport: portrepos.SessionRouteTransportDirectRuntime, Generation: 1, SessionID: "public", StartedAt: time.Unix(10, 0).UTC(), RemoteSessionID: "runtime", ManagerID: "manager", Sandbox: &portrepos.SessionSandboxRuntime{Enabled: true, CountMode: true, PolicyID: "policy"}},
		{SessionID: "unknown-policy", RemoteSessionID: "runtime-2", ManagerID: "manager"},
	}}
	tunnel := &routedCollectorTunnel{}
	repo := &collectorDomainRepository{merges: make(map[string]*portrepos.SandboxDomainData)}

	newRoutedSandboxDomainCollector(routes, tunnel, repo, time.Minute).collect(context.Background())

	require.Equal(t, []string{"public:public:runtime:/internal/sandbox-domains"}, tunnel.calls)
	require.Equal(t, []string{"audit.example"}, repo.merges["policy"].Denied)
}
