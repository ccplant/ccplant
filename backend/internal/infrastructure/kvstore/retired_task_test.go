package kvstore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

// The Task API was removed in #64. Database upgrades must still preserve
// legacy rows in their dedicated table, including rows without an owner.
func TestRetiredTaskTableSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	url := "file://" + filepath.Join(t.TempDir(), "legacy.db")
	db, err := NewLibSQLStore(ctx, url, "")
	require.NoError(t, err)
	fixtures := []Record{
		{Kind: KindConfigMap, Namespace: "test", Key: "agentapi-task-legacy", Value: []byte("legacy")},
		{Kind: KindConfigMap, Namespace: "test", Key: "legacy-by-label", Labels: map[string]string{"agentapi.proxy/type": "task"}, Value: []byte("labelled")},
	}
	for _, r := range fixtures {
		_, err := db.Create(ctx, r)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
	db, err = NewLibSQLStore(ctx, url, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	for _, r := range fixtures {
		table, err := db.tableContaining(ctx, r.Kind, r.Namespace, r.Key)
		require.NoError(t, err)
		require.Equal(t, "agentapi_tasks", table)
		stored, err := db.Get(ctx, r.Kind, r.Namespace, r.Key)
		require.NoError(t, err)
		require.Equal(t, r.Value, stored.Value)
		require.Equal(t, r.Labels["agentapi.proxy/type"], stored.Labels["agentapi.proxy/type"])
	}
}

func TestRetiredTaskApplication(t *testing.T) {
	ctx := context.Background()
	raw, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "tasks.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	app := ForApplication(raw)
	_, scan := app.(Scanner)
	require.False(t, scan)
	r, err := raw.Create(ctx, Record{Kind: KindConfigMap, Namespace: "ns", Key: "old", Labels: map[string]string{"agentapi.proxy/type": "task", "agentapi.proxy/team-id": "red"}, Value: []byte("fixture")})
	require.NoError(t, err)
	plain := Record{Kind: KindConfigMap, Namespace: "ns", Key: "new", Value: []byte("ordinary")}
	for _, p := range []authzscope.Principal{{UserID: "alice", ActorID: "alice", TeamIDs: []string{"red"}}, {ActorID: "other", TeamIDs: []string{"blue"}}, {Admin: true, ActorID: "admin"}, {}} {
		scoped := authzscope.WithPrincipal(ctx, p)
		for _, c := range []context.Context{scoped, authzscope.WithOwnershipTransfer(scoped), authzscope.WithoutPrincipal(scoped)} {
			_, err = app.Get(c, r.Kind, r.Namespace, r.Key)
			require.ErrorIs(t, err, ErrAccessDenied)
			rows, err := app.List(c, Query{Kind: r.Kind, Namespace: r.Namespace, LabelSelector: "agentapi.proxy/type=task"})
			require.NoError(t, err)
			require.Empty(t, rows)
			stripped := r
			stripped.Labels = nil
			_, err = app.Update(c, stripped)
			require.ErrorIs(t, err, ErrAccessDenied)
			require.ErrorIs(t, app.Delete(c, r.Kind, r.Namespace, r.Key, r.Version), ErrAccessDenied)
			_, err = app.(AtomicMutator).ApplyAtomically(c, []Mutation{{Type: MutationCreate, Record: plain}, {Type: MutationDelete, Record: stripped}})
			require.ErrorIs(t, err, ErrAccessDenied)
		}
	}
	_, err = raw.Get(ctx, plain.Kind, plain.Namespace, plain.Key)
	require.ErrorIs(t, err, ErrNotFound)
	preserved, err := raw.Get(ctx, r.Kind, r.Namespace, r.Key)
	require.NoError(t, err)
	require.Equal(t, r, preserved)
	for _, bad := range []Record{{Kind: r.Kind, Key: "agentapi-task-x"}, {Kind: r.Kind, Key: "agentapi-task-group-x"}, {Kind: r.Kind, Labels: r.Labels}, {Kind: r.Kind, Value: []byte(`{"metadata":{"name":"agentapi-task-hidden"}}`)}} {
		_, err = app.Create(ctx, bad)
		require.ErrorIs(t, err, ErrAccessDenied)
	}
	created, err := app.Create(ctx, plain)
	require.NoError(t, err)
	_, err = app.Update(ctx, created)
	require.NoError(t, err)
	require.ErrorIs(t, app.Delete(ctx, plain.Kind, plain.Namespace, plain.Key, created.Version), ErrConflict)
}

func TestRetiredTaskWorker(t *testing.T) {
	ctx := context.Background()
	db := func() Store {
		raw, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "worker.db"), "")
		require.NoError(t, err)
		t.Cleanup(func() { _ = raw.Close() })
		return raw
	}
	src, dst := db(), db()
	w := &replicationWorker{ctx: ctx, limits: defaultReplicationLimits, primary: ForApplication(src), secondary: ForApplication(dst)}
	r := Record{Kind: KindConfigMap, Namespace: "ns", Key: "legacy", Labels: map[string]string{"agentapi.proxy/type": "task"}, Value: []byte("fixture")}
	w.enqueue(r)
	require.Empty(t, w.jobs)
	k := replicationKey{r.Kind, r.Namespace, r.Key}
	// An old queued key must not erase a newly restored task on the target.
	_, err := dst.Create(ctx, r)
	require.NoError(t, err)
	require.ErrorIs(t, w.reconcile(k), errRetiredTask)
	_, err = dst.Get(ctx, r.Kind, r.Namespace, r.Key)
	require.NoError(t, err)
	_, err = src.Create(ctx, r)
	require.NoError(t, err)
	require.ErrorIs(t, w.reconcile(k), errRetiredTask)
	require.ErrorIs(t, w.reconcile(replicationKey{r.Kind, r.Namespace, "agentapi-task-x"}), errRetiredTask)
	w.jobs = make(map[replicationKey]*replicationJob)
	w.wake = make(chan struct{})
	w.enqueue(Record{Kind: r.Kind, Namespace: r.Namespace, Key: r.Key})
	require.Len(t, w.jobs, 1)
	w.finish(k, w.jobs[k], errRetiredTask)
	require.Empty(t, w.jobs)
}

func TestRetiredTaskNativeConfigMap(t *testing.T) {
	ctx := context.Background()
	old := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "test", ResourceVersion: "1", Labels: map[string]string{"agentapi.proxy/type": "task"}}}
	base := fake.NewSimpleClientset(old)
	cms := ApplicationPersistence(base, nil).CoreV1().ConfigMaps("test")
	_, err := cms.Get(ctx, "old", metav1.GetOptions{})
	require.ErrorIs(t, err, ErrAccessDenied)
	copy := old.DeepCopy()
	copy.Labels = nil
	_, err = cms.Update(ctx, copy, metav1.UpdateOptions{})
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorIs(t, cms.Delete(ctx, "old", metav1.DeleteOptions{}), ErrAccessDenied)
	_, err = cms.Patch(ctx, "old", types.MergePatchType, []byte(`{"metadata":{"labels":null}}`), metav1.PatchOptions{})
	require.ErrorIs(t, err, ErrAccessDenied)
	_, err = cms.Watch(ctx, metav1.ListOptions{})
	require.ErrorIs(t, err, ErrAccessDenied)
	_, err = cms.Apply(ctx, nil, metav1.ApplyOptions{})
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorIs(t, cms.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}), ErrAccessDenied)
	other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ordinary", Namespace: "test", Labels: map[string]string{"agentapi.proxy/type": "sandbox-domains"}}}
	_, err = cms.Create(ctx, other, metav1.CreateOptions{})
	require.NoError(t, err)
	list, err := cms.List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/type in (sandbox-domains,task)"})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, "ordinary", list.Items[0].Name)
	_, err = base.CoreV1().ConfigMaps("test").Get(ctx, "old", metav1.GetOptions{})
	require.NoError(t, err)
}

func TestRetiredTaskEncryptedApplication(t *testing.T) {
	ctx := context.Background()
	raw, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "task.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	keys := map[string]string{"active": randomEncodedKey(t)}
	maintenance := encryptedTestStore(t, raw, "active", keys)
	app := encryptedTestStore(t, ForApplication(raw), "active", keys)
	old, err := maintenance.Create(ctx, Record{Kind: KindConfigMap, Namespace: "ns", Key: "old", Value: []byte(`{"metadata":{"name":"old","labels":{"agentapi.proxy/type":"task"}}}`)})
	require.NoError(t, err)
	for _, c := range []context.Context{ctx, authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: "admin", Admin: true})} {
		_, err = app.Get(c, old.Kind, old.Namespace, old.Key)
		require.ErrorIs(t, err, ErrAccessDenied)
		_, err = app.Create(c, Record{Kind: KindConfigMap, Namespace: "ns", Key: "new", Value: []byte(`{"metadata":{"name":"agentapi-task-hidden"}}`)})
		require.ErrorIs(t, err, ErrAccessDenied)
		require.ErrorIs(t, app.Delete(c, old.Kind, old.Namespace, old.Key, old.Version), ErrAccessDenied)
	}
	preserved, err := maintenance.Get(ctx, old.Kind, old.Namespace, old.Key)
	require.NoError(t, err)
	require.Equal(t, old.Value, preserved.Value)
}

func TestRetiredTaskPhysicalTable(t *testing.T) {
	ctx := context.Background()
	raw, err := NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "legacy.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	old, err := raw.Create(ctx, Record{Kind: KindConfigMap, Namespace: "ns", Key: "nonstandard", Labels: map[string]string{"agentapi.proxy/type": "task"}, Value: []byte("old")})
	require.NoError(t, err)
	// Simulate a pre-existing row whose metadata no longer identifies it.
	metadata, err := marshalRecordMetadata(nil)
	require.NoError(t, err)
	_, err = raw.db.ExecContext(ctx, "UPDATE agentapi_tasks SET metadata = ? WHERE key = ?", metadata, old.Key)
	require.NoError(t, err)
	old, err = raw.Get(ctx, old.Kind, old.Namespace, old.Key)
	require.NoError(t, err)
	require.False(t, taskRecord(old))
	app := ForApplication(raw)
	_, err = app.Get(ctx, old.Kind, old.Namespace, old.Key)
	require.ErrorIs(t, err, ErrAccessDenied)
	_, err = app.Update(ctx, old)
	require.ErrorIs(t, err, ErrAccessDenied)
	require.ErrorIs(t, app.Delete(ctx, old.Kind, old.Namespace, old.Key, old.Version), ErrAccessDenied)
	got, err := raw.Get(ctx, old.Kind, old.Namespace, old.Key)
	require.NoError(t, err)
	require.Equal(t, old, got)
}
