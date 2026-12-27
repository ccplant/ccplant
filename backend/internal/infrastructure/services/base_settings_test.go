package services

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestResolveBaseSettingsSource(t *testing.T) {
	for _, tc := range []struct {
		name       string
		baseName   string
		injected   bool
		wantServer string
	}{
		{"legacy workload store", "agentapi-settings-base", false, "workload"},
		{"application store takes precedence", "agentapi-settings-base", true, "application"},
		{"missing base is optional", "absent", true, ""},
		{"empty name disables base", "", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := func(namespace, server string) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "agentapi-settings-base", Namespace: namespace},
					Data:       map[string][]byte{"settings.json": []byte(`{"mcp_servers":{"` + server + `":{"type":"http","url":"https://example.com/mcp"}}}`)},
				}
			}
			manager := &KubernetesSessionManager{
				client:    fake.NewSimpleClientset(secret("workloads", "workload")),
				namespace: "workloads",
				k8sConfig: &config.KubernetesSessionConfig{SettingsBaseSecret: tc.baseName},
			}
			if tc.injected {
				manager.SetSettingsSecretClient(fake.NewSimpleClientset(secret("app", "application")), "app")
			}
			settings := manager.resolveSettings(context.Background(), nil, &entities.RunServerRequest{})
			if tc.wantServer == "" {
				require.Empty(t, settings.MCPServers)
			} else {
				require.Len(t, settings.MCPServers, 1)
				require.Contains(t, settings.MCPServers, tc.wantServer)
			}
		})
	}
}

func TestResolveSettingsReadsLegacyMCPBaseFromApplicationStore(t *testing.T) {
	const namespace = "app"
	legacy := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mcp-servers-base", Namespace: namespace},
		Data:       map[string][]byte{"mcp-servers.json": []byte(`{"mcpServers":{"legacy":{"type":"http","url":"https://legacy.example/mcp"},"shared":{"type":"http","url":"https://legacy.example/shared"}}}`)},
	}
	unified := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-settings-base", Namespace: namespace},
		Data:       map[string][]byte{"settings.json": []byte(`{"mcp_servers":{"shared":{"type":"http","url":"https://settings.example/shared"}}}`)},
	}
	manager := &KubernetesSessionManager{
		client:    fake.NewSimpleClientset(),
		namespace: "workloads",
		k8sConfig: &config.KubernetesSessionConfig{
			MCPServersBaseSecret: "mcp-servers-base",
			SettingsBaseSecret:   "agentapi-settings-base",
		},
	}
	manager.SetSettingsSecretClient(fake.NewSimpleClientset(legacy, unified), namespace)

	settings := manager.resolveSettings(context.Background(), nil, &entities.RunServerRequest{})
	require.Len(t, settings.MCPServers, 2)
	legacyServer, ok := settings.MCPServers["legacy"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "https://legacy.example/mcp", legacyServer["url"])
	sharedServer, ok := settings.MCPServers["shared"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "https://settings.example/shared", sharedServer["url"])
}

func TestResolveSettingsReadsLegacyMCPBaseFromLibSQL(t *testing.T) {
	ctx := context.Background()
	const namespace = "app"
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "settings.db"), "")
	require.NoError(t, err)
	persistence := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	_, err = persistence.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mcp-servers-base", Namespace: namespace},
		Data:       map[string][]byte{"mcp-servers.json": []byte(`{"mcpServers":{"global":{"type":"http","url":"https://global.example/mcp"}}}`)},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	manager := &KubernetesSessionManager{
		client:    fake.NewSimpleClientset(),
		namespace: "workloads",
		k8sConfig: &config.KubernetesSessionConfig{MCPServersBaseSecret: "mcp-servers-base"},
	}
	manager.SetSettingsSecretClient(persistence, namespace)

	settings := manager.resolveSettings(ctx, nil, &entities.RunServerRequest{})
	require.Contains(t, settings.MCPServers, "global")
}

func TestResolveSettingsReadsEncryptedBaseFromLibSQLAsNonAdmin(t *testing.T) {
	ctx := context.Background()
	const namespace = "app"
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "settings.db"), "")
	require.NoError(t, err)
	keyring, err := kvstore.NewLocalKeyring("current", map[string]string{
		"current": base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
	})
	require.NoError(t, err)
	store, err := kvstore.NewEncryptedStore(backend, keyring)
	require.NoError(t, err)
	persistence := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	_, err = persistence.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agentapi-settings-base",
			Namespace: namespace,
			Labels:    map[string]string{"resource": "settings", "agentapi.proxy/settings-name": "base"},
		},
		Data: map[string][]byte{"settings.json": []byte(`{"mcp_servers":{"global":{"type":"http","url":"https://global.example/mcp"}}}`)},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	manager := &KubernetesSessionManager{
		client:    fake.NewSimpleClientset(),
		namespace: "workloads",
		k8sConfig: &config.KubernetesSessionConfig{SettingsBaseSecret: "agentapi-settings-base"},
	}
	manager.SetSettingsSecretClient(persistence, namespace)
	userCtx := authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: "alice", UserID: "alice"})

	settings := manager.resolveSettings(userCtx, nil, &entities.RunServerRequest{UserID: "alice"})
	require.Contains(t, settings.MCPServers, "global")
}

func TestResolveSettingsReadsCanonicalBaseFromRepository(t *testing.T) {
	server := entities.NewMCPServer("global", "http")
	server.SetURL("https://global.example/mcp")
	servers := entities.NewMCPServersSettings()
	servers.SetServer("global", server)
	base := entities.NewSettings("base")
	base.SetMCPServers(servers)

	manager := &KubernetesSessionManager{
		client:       fake.NewSimpleClientset(),
		namespace:    "workloads",
		k8sConfig:    &config.KubernetesSessionConfig{SettingsBaseSecret: "agentapi-settings-base"},
		settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"base": base}},
	}

	settings := manager.resolveSettings(context.Background(), nil, &entities.RunServerRequest{})
	require.Contains(t, settings.MCPServers, "global")
}

func TestLegacyTeamSettingsPatchOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		labels     map[string]string
		allowed    bool
	}{
		{"legacy team patch", "{}", nil, true},
		{"managed without owner", "{}", map[string]string{"agentapi.proxy/settings": "true"}, false},
		{"colliding personal record", `{"name":"org-team"}`, nil, false},
		{"different label", "{}", map[string]string{"agentapi.proxy/settings-name": "other"}, false},
		{"explicit team", `{"name":"org/team"}`, map[string]string{"agentapi.proxy/settings-name": "org-team"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agentapi-settings-org-team", Namespace: "test", Labels: tc.labels}, Data: map[string][]byte{"settings.json": []byte(tc.body)}}
			manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(secret), namespace: "test"}
			require.Equal(t, tc.allowed, manager.readSettingsPatchByName(t.Context(), "org/team") != nil)
		})
	}
}
