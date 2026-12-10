package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadSessionManagerInstallManifest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "manager.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
version: v1
kind: SessionManager
metadata:
  name: builders
  namespace: sessions
spec:
  upstream: https://ccplant.example.com
  pool: build
  wait: false
  secretsOnly: true
valueOverrides:
  replicaCount: 2
  session:
    imagePullPolicy: Always
`), 0o600))

	command := newSessionManagerInstallCommand()
	opts := sessionManagerInstallOptions{release: "session-manager", namespace: "ccplant-session", wait: true}
	require.NoError(t, loadSessionManagerInstallManifest(path, command.Flags(), &opts))
	require.Equal(t, "builders", opts.release)
	require.Equal(t, "sessions", opts.namespace)
	require.Equal(t, "https://ccplant.example.com", opts.upstream)
	require.Equal(t, "build", opts.pool)
	require.False(t, opts.wait)
	require.True(t, opts.secretsOnly)
	require.Equal(t, float64(2), opts.valueOverrides["replicaCount"])
}

func TestLoadSessionManagerInstallManifestKeepsExplicitFlags(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "manager.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
version: v1
kind: SessionManager
metadata:
  name: manager
  namespace: from-manifest
spec:
  upstream: https://manifest.example.com
`), 0o600))

	command := newSessionManagerInstallCommand()
	require.NoError(t, command.Flags().Set("namespace", "from-flag"))
	opts := sessionManagerInstallOptions{namespace: "from-flag"}
	require.NoError(t, loadSessionManagerInstallManifest(path, command.Flags(), &opts))
	require.Equal(t, "from-flag", opts.namespace)
	require.Equal(t, "https://manifest.example.com", opts.upstream)
}

func TestMergeSessionManagerValuesPreservesOverridesAndManagedValues(t *testing.T) {
	t.Parallel()
	got := mergeSessionManagerValues(
		map[string]any{"replicaCount": 2, "session": map[string]any{"imagePullPolicy": "Always", "pvc": map[string]any{"enabled": false}}},
		map[string]any{"session": map[string]any{"pvc": map[string]any{"enabled": true, "storageSize": "20Gi"}}},
	)
	require.Equal(t, 2, got["replicaCount"])
	session := got["session"].(map[string]any)
	require.Equal(t, "Always", session["imagePullPolicy"])
	require.Equal(t, map[string]any{"enabled": true, "storageSize": "20Gi"}, session["pvc"])
}

func TestLoadSessionManagerInstallManifestRejectsUnknownField(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "manager.yaml")
	require.NoError(t, os.WriteFile(path, []byte("version: v1\nkind: SessionManager\nspec:\n  unknown: value\n"), 0o600))

	err := loadSessionManagerInstallManifest(path, newSessionManagerInstallCommand().Flags(), &sessionManagerInstallOptions{})
	require.ErrorContains(t, err, "unknown")
}

func TestSessionManagerInstallFileDoesNotTreatHelmValuesAsManifest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "values.yaml")
	require.NoError(t, os.WriteFile(path, []byte("replicaCount: 3\n"), 0o600))

	command := newSessionManagerInstallCommand()
	command.SetArgs([]string{"-f", path})
	err := command.Execute()
	require.ErrorContains(t, err, "decode SessionManager manifest")
}

func TestLoadSessionManagerInstallManifestRequiresKubernetesMetadata(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "missing name",
			content: "version: v1\nkind: SessionManager\nmetadata:\n  namespace: sessions\nspec:\n  type: kubernetes\n",
			want:    "metadata.name is required",
		},
		{
			name:    "empty namespace",
			content: "version: v1\nkind: SessionManager\nmetadata:\n  name: manager\n  namespace: '  '\nspec: {}\n",
			want:    "metadata.namespace is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "manager.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))
			err := loadSessionManagerInstallManifest(path, newSessionManagerInstallCommand().Flags(), &sessionManagerInstallOptions{targetType: "kubernetes"})
			require.ErrorContains(t, err, tt.want)
		})
	}
}
