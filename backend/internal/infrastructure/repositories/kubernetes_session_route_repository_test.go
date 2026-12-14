package repositories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

func TestKubernetesSessionRouteRepositoryLabelsRoutesWithOwningSessionID(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()

	if err := repo.Save(ctx, &portrepos.SessionRoute{SessionID: "public-local", RemoteSessionID: "runtime-local"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Save(ctx, &portrepos.SessionRoute{SessionID: "public-external", RemoteSessionID: "runtime-external", ManagerID: "manager-a"}); err != nil {
		t.Fatal(err)
	}

	local, err := client.CoreV1().Secrets("test").Get(ctx, SessionRouteSecretPrefix+"public-local", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := local.Labels["agentapi.proxy/session-id"]; got != "runtime-local" {
		t.Fatalf("local route session-id label = %q, want runtime-local", got)
	}

	external, err := client.CoreV1().Secrets("test").Get(ctx, SessionRouteSecretPrefix+"public-external", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := external.Labels["agentapi.proxy/session-id"]; got != "public-external" {
		t.Fatalf("external route session-id label = %q, want public-external", got)
	}
}

func TestKubernetesSessionRouteRepositoryPersistsAnnotations(t *testing.T) {
	client := fake.NewSimpleClientset()
	writer := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	want := entities.SessionAnnotations{
		PRURL: "https://example.test/pull/1", Description: "remote work", RunningTask: "testing",
	}
	if err := writer.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", Annotations: want}); err != nil {
		t.Fatal(err)
	}

	reader := NewKubernetesSessionRouteRepository(client, "test")
	route, err := reader.Get(ctx, "session-a")
	require.NoError(t, err)
	require.Equal(t, want, route.Annotations)
	routes, err := reader.List(ctx, "")
	require.NoError(t, err)
	require.Len(t, routes, 1)
	require.Equal(t, want, routes[0].Annotations)
}

func TestKubernetesSessionRouteRepositoryPersistsSecretCapability(t *testing.T) {
	client := fake.NewSimpleClientset()
	writer := NewKubernetesSessionRouteRepository(client, "test")
	wantIDs := []string{"sec_a", "sec_b"}
	wantRefs := []entities.ProfileSecretReference{{SettingsName: "team-a", SecretID: "sec_a"}, {SettingsName: "alice", SecretID: "sec_b"}}
	require.NoError(t, writer.Save(context.Background(), &portrepos.SessionRoute{SessionID: "session-a", SettingsName: "team-a", AuthorizedSecretIDs: wantIDs, AuthorizedSecretReferences: wantRefs}))

	reader := NewKubernetesSessionRouteRepository(client, "test")
	route, err := reader.Get(context.Background(), "session-a")
	require.NoError(t, err)
	require.Equal(t, "team-a", route.SettingsName)
	require.Equal(t, wantIDs, route.AuthorizedSecretIDs)
	require.Equal(t, wantRefs, route.AuthorizedSecretReferences)
	route.AuthorizedSecretIDs[0] = "mutated"
	route.AuthorizedSecretReferences[0].SecretID = "mutated"
	again, err := reader.Get(context.Background(), "session-a")
	require.NoError(t, err)
	require.Equal(t, wantIDs, again.AuthorizedSecretIDs)
	require.Equal(t, wantRefs, again.AuthorizedSecretReferences)
}

func TestKubernetesSessionRouteRepositoryPersistsSandboxRuntime(t *testing.T) {
	client := fake.NewSimpleClientset()
	writer := NewKubernetesSessionRouteRepository(client, "test")
	want := &portrepos.SessionSandboxRuntime{Enabled: true, CountMode: true, PolicyID: "policy-a"}
	require.NoError(t, writer.Save(context.Background(), &portrepos.SessionRoute{SessionID: "session-a", Sandbox: want}))

	reader := NewKubernetesSessionRouteRepository(client, "test")
	got, err := reader.Get(context.Background(), "session-a")
	require.NoError(t, err)
	require.Equal(t, want, got.Sandbox)
}

func TestKubernetesSessionRouteRepositorySaveUpdatesExistingSecret(t *testing.T) {
	repo := NewKubernetesSessionRouteRepository(fake.NewSimpleClientset(), "test")
	ctx := context.Background()
	route := &portrepos.SessionRoute{SessionID: "session-a", ManagerID: "manager-a"}
	require.NoError(t, repo.Save(ctx, route))
	route.RemoteSessionID = "remote-a"
	route.Transport = portrepos.SessionRouteTransportDirectRuntime
	route.RuntimeTokenHash = "hash-a"
	route.Generation = 2
	route.Pool = "linux"
	require.NoError(t, repo.Save(ctx, route))
	route, err := repo.Get(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	if route == nil || route.RemoteSessionID != "remote-a" || route.Transport != "direct_session_runtime" || route.RuntimeTokenHash != "hash-a" || route.Generation != 2 || route.Pool != "linux" {
		t.Fatalf("route was not updated: %#v", route)
	}
}

func TestSessionRouteSnapshotCannotOverwriteOrResurrect(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	// The fake tracker does not implement the API server's optimistic locking.
	resource := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	client.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		action.(k8stesting.CreateAction).GetObject().(*corev1.Secret).ResourceVersion = "1"
		return false, nil, nil
	})
	client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		incoming := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		current, err := client.Tracker().Get(resource, incoming.Namespace, incoming.Name)
		if err != nil {
			return true, nil, err
		}
		if incoming.ResourceVersion != current.(*corev1.Secret).ResourceVersion {
			return true, nil, apierrors.NewConflict(resource.GroupResource(), incoming.Name, errors.New("stale resourceVersion"))
		}
		incoming.ResourceVersion += "1"
		return false, nil, nil
	})
	writer := NewKubernetesSessionRouteRepository(client, "test")
	replica := NewKubernetesSessionRouteRepository(client, "test")
	at := time.Unix(100, 0)
	route := &portrepos.SessionRoute{SessionID: "session-a", RemoteSessionID: "runtime-a", ManagerID: "manager-a", Status: "running", StatusUpdatedAt: at}
	require.NoError(t, writer.Save(ctx, route))
	stale, err := replica.Get(ctx, route.SessionID)
	require.NoError(t, err)

	duplicate := &portrepos.SessionRoute{SessionID: route.SessionID, RemoteSessionID: "runtime-b"}
	require.True(t, apierrors.IsAlreadyExists(replica.Save(ctx, duplicate)))
	route.Status, route.StatusUpdatedAt = "suspended", at.Add(time.Second)
	require.NoError(t, writer.Save(ctx, route))
	stale.Status, stale.StatusUpdatedAt = "active", at.Add(2*time.Second)
	require.True(t, apierrors.IsConflict(replica.Save(ctx, stale)))
	fresh, err := replica.GetFresh(ctx, route.SessionID)
	require.NoError(t, err)
	require.Equal(t, "suspended", fresh.Status)
	fresh.Status, fresh.StatusUpdatedAt = "running", at
	require.True(t, apierrors.IsConflict(replica.Save(ctx, fresh)))
	fresh.StatusUpdatedAt = route.StatusUpdatedAt
	require.True(t, apierrors.IsConflict(replica.Save(ctx, fresh)))

	require.NoError(t, writer.Delete(ctx, route.SessionID))
	require.True(t, apierrors.IsNotFound(replica.Save(ctx, stale)))
	absent, err := replica.GetFresh(ctx, route.SessionID)
	require.NoError(t, err)
	require.Nil(t, absent)
}

func TestKubernetesSessionRouteRepositoryCachesGets(t *testing.T) {
	client := fake.NewSimpleClientset()
	writer := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	if err := writer.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", ManagerID: "manager-a", Tags: map[string]string{"env": "test"}}); err != nil {
		t.Fatal(err)
	}
	repo := NewKubernetesSessionRouteRepository(client, "test")
	before := len(client.Actions())
	first, err := repo.Get(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	first.Tags["env"] = "mutated"
	second, err := repo.Get(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(client.Actions()) - before; got != 1 {
		t.Fatalf("Kubernetes calls = %d, want 1", got)
	}
	if second.Tags["env"] != "test" {
		t.Fatalf("cached route was mutated: %#v", second.Tags)
	}
}

func TestKubernetesSessionRouteRepositoryCachesListsAndFiltersCopies(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	if err := repo.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a", UserID: "alice", Tags: map[string]string{"env": "test"}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Save(ctx, &portrepos.SessionRoute{SessionID: "session-b", UserID: "bob"}); err != nil {
		t.Fatal(err)
	}

	before := len(client.Actions())
	first, err := repo.List(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].SessionID != "session-a" {
		t.Fatalf("List(alice) = %#v", first)
	}
	first[0].Tags["env"] = "mutated"
	second, err := repo.List(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(client.Actions()) - before; got != 1 {
		t.Fatalf("Kubernetes calls = %d, want 1", got)
	}
	if second[0].Tags["env"] != "test" {
		t.Fatalf("cached route was mutated: %#v", second[0].Tags)
	}
}

func TestKubernetesSessionRouteRepositoryWritesThroughListCache(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	if _, err := repo.List(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.Save(ctx, &portrepos.SessionRoute{SessionID: "session-a"}); err != nil {
		t.Fatal(err)
	}
	routes, err := repo.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].SessionID != "session-a" {
		t.Fatalf("List() after Save = %#v", routes)
	}
	if got := len(client.Actions()); got != 2 {
		t.Fatalf("Kubernetes calls after cached Save/List = %d, want 2", got)
	}
	if err := repo.Delete(ctx, "session-a"); err != nil {
		t.Fatal(err)
	}
	routes, err = repo.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 0 {
		t.Fatalf("List() after Delete = %#v", routes)
	}
	if got := len(client.Actions()); got != 3 {
		t.Fatalf("Kubernetes calls after cached Delete/List = %d, want 3", got)
	}
}

func TestKubernetesSessionRouteRepositoryListFilteredUsesIndexedLabels(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	for _, route := range []*portrepos.SessionRoute{
		{SessionID: "wanted", UserID: "alice", Scope: "user", Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "T1"}},
		{SessionID: "other-user", UserID: "bob", Scope: "user", Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "T1"}},
		{SessionID: "other-thread", UserID: "alice", Scope: "user", Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "T2"}},
	} {
		if err := repo.Save(ctx, route); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := repo.ListFiltered(ctx, portrepos.SessionRouteFilter{
		UserID: "alice", Scope: "user", Tags: map[string]string{"slack_channel": "C1", "slack_thread_ts": "T1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].SessionID != "wanted" {
		t.Fatalf("ListFiltered() = %#v", routes)
	}
}

func TestKubernetesSessionRouteRepositoryListFilteredQueriesOnlyAuthorizedTeams(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionRouteRepository(client, "test")
	ctx := context.Background()
	for _, route := range []*portrepos.SessionRoute{
		{SessionID: "team-a", Scope: "team", TeamID: "acme/a"},
		{SessionID: "team-b", Scope: "team", TeamID: "acme/b"},
		{SessionID: "outside", Scope: "team", TeamID: "other/team"},
	} {
		require.NoError(t, repo.Save(ctx, route))
	}

	routes, err := repo.ListFiltered(ctx, portrepos.SessionRouteFilter{
		Scope: "team", TeamIDs: []string{"acme/a", "acme/b"},
	})
	require.NoError(t, err)
	require.Len(t, routes, 2)
	ids := []string{routes[0].SessionID, routes[1].SessionID}
	require.ElementsMatch(t, []string{"team-a", "team-b"}, ids)
}
