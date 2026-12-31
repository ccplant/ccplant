package app

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// Fly's API-side settings builder uses an in-memory Kubernetes client. Resolve
// its signing key before constructing either the builder or the auth provider.
// Return the opened store for the rest of API startup.
func bootstrapFlySigningKey(cfg *config.Config, namespace string) (kvstore.Store, error) {
	appName := os.Getenv("FLY_APP_NAME")
	if appName == "" || cfg.KubernetesSession.ProvisionerToken != "" {
		return nil, nil
	}
	encrypted := func(backend string) bool { return backend == "libsql-encrypted" || backend == "postgres-encrypted" }
	if !encrypted(configuredKVBackend(cfg.KVStore)) {
		return nil, nil
	}
	if secondary := cfg.KVStore.Secondary; secondary != nil && !encrypted(secondary.Backend) {
		return nil, errors.New("API signing key requires encrypted KV replication")
	}
	client := fake.NewSimpleClientset()
	store, _, err := buildApplicationKVStore(cfg.KVStore, client)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Preview databases can be cloned from another deployment. Never reuse
	// another Fly application's key even when the KV namespace was copied.
	secrets := kvstore.NewKubernetesAdapter(client, store).CoreV1().Secrets(namespace)
	token, err := services.LoadOrCreateProvisionerToken(ctx, secrets, kvstore.APISigningKeyPrefix+appName)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	if raw, decodeErr := hex.DecodeString(token); decodeErr != nil || len(raw) != 32 {
		_ = store.Close()
		return nil, errors.New("invalid stored API signing key")
	}
	cfg.KubernetesSession.ProvisionerToken = token
	return store, nil
}
