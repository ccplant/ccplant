package repositories

import (
	"context"
	"path/filepath"
	"sync/atomic"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/client-go/kubernetes/fake"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestPersonalAPIKeySecretName(t *testing.T) {
	repo := &KubernetesPersonalAPIKeyRepository{}

	tests := []struct {
		name   string
		userID string
	}{
		{name: "legacy compatible", userID: "example-user"},
		{name: "underscore", userID: "example_user"},
		{name: "uppercase", userID: "Takutaka"},
		{name: "symbols", userID: "team/user@example.com"},
		{name: "long", userID: strings.Repeat("a", 300)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := repo.secretName(tt.userID)
			if errs := validation.IsDNS1123Subdomain(got); len(errs) != 0 {
				t.Fatalf("secretName(%q) = %q, not a valid DNS-1123 subdomain: %v", tt.userID, got, errs)
			}
		})
	}

	if got, want := repo.secretName("example-user"), PersonalAPIKeySecretPrefix+"example-user"; got != want {
		t.Fatalf("secretName() changed a legacy-compatible name: got %q, want %q", got, want)
	}

	if got, want := repo.secretName("example_user"), PersonalAPIKeySecretPrefix+"example-user"; got != want {
		t.Fatalf("secretName() did not sanitize an underscore: got %q, want %q", got, want)
	}
}

type personalKeyUpdateBarrier struct {
	kvstore.Store
	pause   atomic.Bool
	entered chan struct{}
	resume  chan struct{}
}

func (b *personalKeyUpdateBarrier) Update(ctx context.Context, rec kvstore.Record) (kvstore.Record, error) {
	if b.pause.CompareAndSwap(true, false) {
		close(b.entered)
		<-b.resume
	}
	return b.Store.Update(ctx, rec)
}

func TestPersonalAPIKeyStaleRevocation(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "keys.db"), "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	barrier := &personalKeyUpdateBarrier{Store: store, entered: make(chan struct{}), resume: make(chan struct{})}
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), barrier)
	repo := NewKubernetesPersonalAPIKeyRepository(client, "test")
	first := entities.NewPersonalAPIKey("owner", "first-fixture-key")
	require.NoError(t, repo.Save(ctx, first))
	require.ErrorIs(t, repo.Save(ctx, entities.NewPersonalAPIKey("owner", "another")), entities.ErrPersonalAPIKeyConflict)

	barrier.pause.Store(true)
	stale := make(chan error, 1)
	go func() { stale <- repo.Delete(ctx, "owner") }()
	<-barrier.entered
	defer func() {
		if barrier.resume != nil {
			close(barrier.resume)
		}
	}()
	require.NoError(t, repo.Delete(ctx, "owner"))
	_, err = repo.FindBySecret(ctx, first.APIKey())
	require.ErrorIs(t, err, entities.ErrPersonalAPIKeyNotFound)
	replacement := entities.NewPersonalAPIKey("owner", "replacement-fixture-key")
	require.NoError(t, repo.Save(ctx, replacement))
	close(barrier.resume)
	require.ErrorIs(t, <-stale, entities.ErrPersonalAPIKeyConflict)
	barrier.resume = nil
	current, err := repo.FindByUserID(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, replacement.APIKey(), current.APIKey())

	require.NoError(t, repo.Save(ctx, entities.NewPersonalAPIKey("other_user", "other-fixture-key")))
	_, err = repo.FindByUserID(ctx, "other-user")
	require.ErrorIs(t, err, entities.ErrPersonalAPIKeyNotFound)
	require.ErrorIs(t, repo.Delete(ctx, "other-user"), entities.ErrPersonalAPIKeyNotFound)
}
