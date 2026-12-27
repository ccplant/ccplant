package repositories

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type sandboxTestAuth struct {
	services.AuthService
	user *entities.User
}

func (a sandboxTestAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return a.user, nil
}

func sandboxTestRequest(t *testing.T, teams ...string) context.Context {
	t.Helper()
	user := entities.NewUser("alice", entities.UserTypeRegular, "alice")
	user.SetResolvedTeamIDs(teams)
	user.SetPermissions(append(user.Permissions(), entities.SandboxDomainPermissions()...))
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/sandbox-policies", nil), httptest.NewRecorder())
	c.Request().Header.Set("X-API-Key", "sandbox-test")
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, sandboxTestAuth{user: user})(func(echo.Context) error { return nil })(c))
	return c.Request().Context()
}

func sandboxFixture(t *testing.T) (*KVStoreSandboxDomainRepository, *KubernetesSandboxPolicyRepository, *entities.SandboxPolicy) {
	t.Helper()
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "domains.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	policies := NewKubernetesSandboxPolicyRepository(kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store), "test")
	policy := entities.NewSandboxPolicy("policy", "sandbox", "", nil, nil, entities.ScopeUser, "alice", "")
	createSandboxFixture(t, policies, policy)
	policy, err = policies.GetByID(ctx, policy.ID())
	require.NoError(t, err)
	return NewKVStoreSandboxDomainRepository(store, "test", policies), policies, policy
}

func sandboxRead(t *testing.T, repo *KVStoreSandboxDomainRepository, ctx context.Context, policy *entities.SandboxPolicy) *portrepos.SandboxDomainData {
	t.Helper()
	grant, ok := auth.AuthorizeSandboxPolicyDomainsRead(ctx, auth.SandboxPolicyDomainTarget(policy))
	require.True(t, ok)
	data, err := repo.Get(ctx, policy.ID(), grant)
	require.NoError(t, err)
	return data
}

func sandboxMergeGrant(t *testing.T, repo *KVStoreSandboxDomainRepository, ctx context.Context, policy *entities.SandboxPolicy, allowed, denied []string) auth.SandboxDomainMergeGrant {
	t.Helper()
	source := auth.SandboxDomainSource{Runtime: auth.SandboxDomainTarget{ID: "runtime", CreatedAt: time.Now()}, PolicyID: policy.ID(), PolicyVersion: policy.DomainVersion()}
	grant, err := repo.AuthorizeCollection(ctx, source)
	require.NoError(t, err)
	merge, ok := grant.Complete(ctx, func(context.Context) auth.SandboxDomainSource { return source }, allowed, denied)
	require.True(t, ok)
	return merge
}

func TestSandboxDomainPublicationReadsLegacyAndMerges(t *testing.T) {
	repo, policies, policy := sandboxFixture(t)
	ctx := sandboxTestRequest(t)
	document, err := policies.client.CoreV1().ConfigMaps("test").Get(ctx, policies.configMapName(policy.ID()), metav1.GetOptions{})
	require.NoError(t, err)
	delete(document.Annotations, sandboxDomainVersionAnnotation)
	_, err = policies.client.CoreV1().ConfigMaps("test").Update(ctx, document, metav1.UpdateOptions{})
	require.NoError(t, err)
	legacyKey := repo.recordName(policy.ID())
	legacyData := `{"allowed":["legacy.example"],"denied":[],"ignored":["skip.example"],"updated_at":"2026-12-11T12:00:00Z"}`
	doc := map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": legacyKey, "namespace": "test", "labels": repo.labels(policy.ID())},
		"data":     map[string]string{sandboxDomainDataKey: legacyData},
	}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	_, err = repo.store.Create(ctx, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: "test", Key: legacyKey, Labels: repo.labels(policy.ID()), Value: raw})
	require.NoError(t, err)
	require.Equal(t, []string{"skip.example"}, sandboxRead(t, repo, ctx, policy).Ignored)

	write, ok := auth.AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx, auth.SandboxPolicyDomainTarget(policy))
	require.True(t, ok)
	_, err = repo.ReplaceIgnored(ctx, policy.ID(), []string{"ignored.example"}, time.Now(), write)
	require.NoError(t, err)
	collect := auth.WithSandboxDomainCollection(context.Background())
	merge := sandboxMergeGrant(t, repo, collect, policy, []string{"second.example"}, []string{"blocked.example"})
	_, err = repo.MergeObserved(collect, policy.ID(), time.Now(), []auth.SandboxDomainMergeGrant{merge})
	require.NoError(t, err)
	loaded := sandboxRead(t, repo, ctx, policy)
	require.Equal(t, []string{"legacy.example", "second.example"}, loaded.Allowed)
	require.Equal(t, []string{"blocked.example"}, loaded.Denied)
	require.Equal(t, []string{"ignored.example"}, loaded.Ignored)
	records, err := repo.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: "test", LabelSelector: LabelSandboxDomainType + "=" + LabelSandboxDomainTypeValue})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.NotEqual(t, legacyKey, records[0].Key)
}

type sandboxPublicationHook struct {
	kvstore.Store
	afterCreate func()
}

func (s *sandboxPublicationHook) Create(ctx context.Context, record kvstore.Record) (kvstore.Record, error) {
	created, err := s.Store.Create(ctx, record)
	if err == nil {
		s.afterCreate()
	}
	return created, err
}

func TestSandboxDomainPublicationFencesTransferAndReplacement(t *testing.T) {
	for _, tc := range []string{"transfer", "replacement"} {
		t.Run(tc, func(t *testing.T) {
			repo, policies, policy := sandboxFixture(t)
			ctx := sandboxTestRequest(t, "org/team")
			write, ok := auth.AuthorizeSandboxPolicyDomainsReplaceIgnored(ctx, auth.SandboxPolicyDomainTarget(policy))
			require.True(t, ok)
			_, err := repo.ReplaceIgnored(ctx, policy.ID(), []string{"original.example"}, time.Now(), write)
			require.NoError(t, err)
			collection := auth.WithSandboxDomainCollection(context.Background())
			merge := sandboxMergeGrant(t, repo, collection, policy, nil, []string{"stale.example"})
			var once sync.Once
			repo.store = &sandboxPublicationHook{Store: repo.store, afterCreate: func() {
				once.Do(func() {
					if tc == "transfer" {
						grant, allowed := auth.AuthorizeSandboxPolicyDomainsRebind(ctx, policy, entities.ScopeTeam, "alice", "org/team")
						require.True(t, allowed)
						require.NoError(t, policies.TransferSandboxPolicy(ctx, policy.ID(), portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"}, grant))
					} else {
						grant, allowed := auth.AuthorizeSandboxPolicyDomainsCleanup(ctx, policy)
						require.True(t, allowed)
						require.NoError(t, repo.DeletePolicy(ctx, policy.ID(), grant))
						createSandboxFixture(t, policies, entities.NewSandboxPolicy(policy.ID(), policy.Name(), "", nil, nil, entities.ScopeUser, "alice", ""))
					}
				})
			}}
			_, err = repo.MergeObserved(collection, policy.ID(), time.Now(), []auth.SandboxDomainMergeGrant{merge})
			require.ErrorIs(t, err, portrepos.ErrSandboxDomainTargetChanged)
			current, err := policies.GetByID(ctx, policy.ID())
			require.NoError(t, err)
			data := sandboxRead(t, repo, ctx, current)
			if tc == "transfer" {
				require.Equal(t, []string{"original.example"}, data.Ignored)
				require.Empty(t, data.Denied)
			} else {
				require.Nil(t, data)
			}
		})
	}
}

func TestSandboxDomainPublicationConcurrentMerges(t *testing.T) {
	repo, _, policy := sandboxFixture(t)
	ctx := auth.WithSandboxDomainCollection(context.Background())
	grant := sandboxMergeGrant(t, repo, ctx, policy, nil, []string{"first.example"})
	second := sandboxMergeGrant(t, repo, ctx, policy, nil, []string{"second.example"})
	grants := []auth.SandboxDomainMergeGrant{grant}
	interleaved := false
	repo.store = &sandboxPublicationHook{Store: repo.store, afterCreate: func() {
		if !interleaved {
			interleaved = true
			_, err := repo.MergeObserved(ctx, policy.ID(), time.Now(), []auth.SandboxDomainMergeGrant{second})
			require.NoError(t, err)
		}
	}}
	_, err := repo.MergeObserved(ctx, policy.ID(), time.Now(), grants)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"first.example", "second.example"}, sandboxRead(t, repo, sandboxTestRequest(t), policy).Denied)
}

func createSandboxFixture(t *testing.T, repo *KubernetesSandboxPolicyRepository, p *entities.SandboxPolicy) {
	t.Helper()
	ctx := sandboxTestRequest(t)
	grant, ok := auth.AuthorizeSandboxPolicy[auth.PolicyCreate](ctx, p)
	require.True(t, ok)
	require.NoError(t, repo.Create(ctx, p, grant))
}

func TestSandboxPolicyUpdateFencesStaleAndForeignRequests(t *testing.T) {
	_, repo, p := sandboxFixture(t)
	ctx := sandboxTestRequest(t)
	grant, ok := auth.AuthorizeSandboxPolicy[auth.PolicyUpdate](ctx, p)
	require.True(t, ok)
	p.SetName("updated")
	require.ErrorIs(t, repo.Update(sandboxTestRequest(t), p, grant), portrepos.ErrResourceOwnershipConflict)
	require.NoError(t, repo.Update(ctx, p, grant))
	require.ErrorIs(t, repo.Update(ctx, p, grant), portrepos.ErrResourceOwnershipConflict)
}

func TestSandboxDomainPublicationFencesRuntimeReplacement(t *testing.T) {
	repo, _, policy := sandboxFixture(t)
	ctx := auth.WithSandboxDomainCollection(context.Background())
	source := auth.SandboxDomainSource{Runtime: auth.SandboxDomainTarget{ID: "runtime", RuntimeGeneration: 1}, PolicyID: policy.ID(), PolicyVersion: policy.DomainVersion()}
	grant, err := repo.AuthorizeCollection(ctx, source)
	require.NoError(t, err)
	merge, ok := grant.Complete(ctx, func(context.Context) auth.SandboxDomainSource { return source }, []string{"stale.example"}, nil)
	require.True(t, ok)
	repo.store = &sandboxPublicationHook{Store: repo.store, afterCreate: func() { source.Runtime.RuntimeGeneration++ }}
	_, err = repo.MergeObserved(ctx, policy.ID(), time.Now(), []auth.SandboxDomainMergeGrant{merge})
	require.ErrorIs(t, err, portrepos.ErrSandboxDomainTargetChanged)
	require.Equal(t, int64(2), source.Runtime.RuntimeGeneration)
	require.Nil(t, sandboxRead(t, repo, sandboxTestRequest(t), policy))
}
