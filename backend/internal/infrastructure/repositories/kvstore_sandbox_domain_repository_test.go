package repositories

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKVStoreSandboxDomainRepositoryPersistsAndMergesWithLibSQL(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "domains.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := NewKVStoreSandboxDomainRepository(store, "test", nil)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	_, err = repo.replaceIgnored(ctx, "POLICY-1", []string{"ignored.example"}, now, func() error { return nil })
	require.NoError(t, err)
	stored, err := repo.MergeObserved(ctx, "POLICY-1", []string{"b.example", "a.example", "a.example"}, []string{"blocked.example"}, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, []string{"a.example", "b.example"}, stored.Allowed)
	require.Equal(t, []string{"blocked.example"}, stored.Denied)
	require.Equal(t, []string{"ignored.example"}, stored.Ignored)

	loaded, err := repo.get(ctx, "POLICY-1")
	require.NoError(t, err)
	require.Equal(t, stored, loaded)
	records, err := store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: "test", LabelSelector: LabelSandboxDomainType + "=" + LabelSandboxDomainTypeValue})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "agentapi-sandbox-domains-policy-1", records[0].Key)
}

func TestKVStoreSandboxDomainRepositoryReadsLegacyKubernetesDocument(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "legacy.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	repo := NewKVStoreSandboxDomainRepository(store, "test", nil)
	legacyData := `{"allowed":["legacy.example"],"denied":[],"ignored":["skip.example"],"updated_at":"2026-12-11T12:00:00Z"}`
	doc := map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": repo.recordName("policy-legacy"), "namespace": "test", "labels": repo.labels("policy-legacy")},
		"data":     map[string]string{sandboxDomainDataKey: legacyData},
	}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	_, err = store.Create(ctx, repo.newRecord("policy-legacy", raw))
	require.NoError(t, err)

	loaded, err := repo.get(ctx, "policy-legacy")
	require.NoError(t, err)
	require.Equal(t, []string{"legacy.example"}, loaded.Allowed)
	require.Equal(t, []string{"skip.example"}, loaded.Ignored)
	_, err = repo.MergeObserved(ctx, "policy-legacy", []string{"new.example"}, nil, time.Now())
	require.NoError(t, err)
	loaded, err = repo.get(ctx, "policy-legacy")
	require.NoError(t, err)
	require.Equal(t, []string{"legacy.example", "new.example"}, loaded.Allowed)
}

func TestKVStoreSandboxDomainRepositoryConcurrentMergePreservesBothWriters(t *testing.T) {
	ctx := context.Background()
	store := kvstore.NewKubernetesStore(fake.NewSimpleClientset())
	repo := NewKVStoreSandboxDomainRepository(store, "test", nil)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, domain := range []string{"first.example", "second.example"} {
		wg.Add(1)
		go func(domain string) {
			defer wg.Done()
			_, mergeErr := repo.MergeObserved(ctx, "policy-race", []string{domain}, nil, time.Now())
			errs <- mergeErr
		}(domain)
	}
	wg.Wait()
	close(errs)
	for mergeErr := range errs {
		require.NoError(t, mergeErr)
	}
	loaded, err := repo.get(ctx, "policy-race")
	require.NoError(t, err)
	require.Equal(t, []string{"first.example", "second.example"}, loaded.Allowed)

	require.NoError(t, repo.Delete(ctx, "policy-race"))
	loaded, err = repo.get(ctx, "policy-race")
	require.NoError(t, err)
	require.Nil(t, loaded)
}
