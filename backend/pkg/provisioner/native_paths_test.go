package provisioner

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestNormalizeNativeSettingsRemapsPathsAndDropsContainerTLS(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	repo := filepath.Join(root, "workdir", "repo")
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", root)
	t.Setenv("AGENTAPI_WORKDIR", filepath.Join(root, "workdir"))
	t.Setenv("AGENTAPI_REPO_DIR", repo)
	t.Setenv("AGENTAPI_PORT", "41000")

	oldRuntimeHome, oldRepo := runtimeHome, workdirRepoPath
	runtimeHome, workdirRepoPath = home, repo
	t.Cleanup(func() {
		runtimeHome, workdirRepoPath = oldRuntimeHome, oldRepo
	})

	settings := &sessionsettings.SessionSettings{
		Env: map[string]string{
			"SSL_CERT_FILE":       "/tmp/scia-ca-bundle.pem",
			"NODE_EXTRA_CA_CERTS": "/etc/scia/ca.pem",
			"HTTPS_PROXY":         "http://127.0.0.1:18081",
		},
		Repository: &sessionsettings.RepositoryConfig{CloneDir: "/home/agentapi/workdir/repo"},
		Files:      []sessionsettings.ManagedFile{{Path: "/home/agentapi/.codex/auth.json"}},
		Storages:   []sessionsettings.StorageAttachment{{MountPath: "/home/agentapi/shared"}, {MountPath: "/data/shared"}},
	}

	normalizeNativeSettings(settings)

	if settings.Repository.CloneDir != filepath.Join(home, "workdir", "repo") {
		t.Fatalf("clone dir = %q", settings.Repository.CloneDir)
	}
	if settings.Files[0].Path != filepath.Join(home, ".codex", "auth.json") {
		t.Fatalf("managed file path = %q", settings.Files[0].Path)
	}
	if settings.Storages[0].MountPath != filepath.Join(home, "shared") {
		t.Fatalf("storage mount path = %q", settings.Storages[0].MountPath)
	}
	if settings.Storages[1].MountPath != "/data/shared" {
		t.Fatalf("absolute storage mount path = %q", settings.Storages[1].MountPath)
	}
	for _, key := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "HTTPS_PROXY"} {
		if _, ok := settings.Env[key]; ok {
			t.Fatalf("container-only environment %s was retained", key)
		}
	}
	if settings.Env["HOME"] != home || settings.Env["AGENTAPI_PORT"] != "41000" {
		t.Fatalf("native environment was not applied: %#v", settings.Env)
	}
}

func TestIsolatedACPInstructions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", root)
	t.Setenv("CCPLANT_ISOLATED", "1")
	s := &Server{nativeFence: os.Stdin}
	settings := &sessionsettings.SessionSettings{}
	settings.Session.AgentType = "codex-acp"
	for _, want := range []string{os.DevNull, filepath.Join(root, "runtime", "acp-profile-instructions")} {
		normalizeNativeSettings(settings)
		_, args := s.buildAgentCommand(settings, settings.Env)
		i := slices.Index(args, "--instructions-file")
		if i < 0 || i+1 >= len(args) || args[i+1] != want {
			t.Fatalf("missing --instructions-file %q in %v", want, args)
		}
		settings.Files = []sessionsettings.ManagedFile{{Path: acp.ProfileInstructionsPath}}
	}
}

func TestDarwinCycleEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin sandbox")
	}
	root := t.TempDir()
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", root)
	t.Setenv("CCPLANT_ISOLATED", "1")
	settings := &sessionsettings.SessionSettings{
		Env:   map[string]string{"AGENTAPI_NATIVE_SESSION_ROOT": "/wrong", "CCPLANT_ISOLATED": "0"},
		Files: []sessionsettings.ManagedFile{{Path: "/tmp/check/CYCLE_ENABLED"}},
	}
	normalizeNativeSettings(settings)
	if settings.Files[0].Path != filepath.Join(root, "runtime", "CYCLE_ENABLED") {
		t.Fatal(settings.Files[0].Path)
	}
	env := sessionProcessEnvironment([]string{"PROVISIONER_TOKEN=test", "SESSION_CONTROL_TOKEN=test"}, []string{"AGENTAPI_NATIVE_SESSION_ROOT", "CCPLANT_ISOLATED"}, settings.Env)
	if !slices.Contains(env, "AGENTAPI_NATIVE_SESSION_ROOT="+root) || !slices.Contains(env, "CCPLANT_ISOLATED=1") || slices.Contains(env, "PROVISIONER_TOKEN=test") || slices.Contains(env, "SESSION_CONTROL_TOKEN=test") {
		t.Fatal("unexpected isolated environment")
	}
}
