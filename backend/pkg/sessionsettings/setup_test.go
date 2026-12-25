package sessionsettings

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryCheckoutTarget(t *testing.T) {
	tests := []struct {
		name      string
		repo      *RepositoryConfig
		wantType  string
		wantValue string
	}{
		{
			name:      "none",
			repo:      &RepositoryConfig{},
			wantType:  "",
			wantValue: "",
		},
		{
			name: "branch",
			repo: &RepositoryConfig{
				Branch: " feature/test ",
			},
			wantType:  "branch",
			wantValue: "feature/test",
		},
		{
			name: "pr",
			repo: &RepositoryConfig{
				PR: " 123 ",
			},
			wantType:  "pr",
			wantValue: "123",
		},
		{
			name: "pr takes precedence over branch",
			repo: &RepositoryConfig{
				Branch: "feature/test",
				PR:     "123",
			},
			wantType:  "pr",
			wantValue: "123",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotType, gotValue := repositoryCheckoutTarget(tt.repo)
			if gotType != tt.wantType || gotValue != tt.wantValue {
				t.Fatalf("repositoryCheckoutTarget() = (%q, %q), want (%q, %q)", gotType, gotValue, tt.wantType, tt.wantValue)
			}
		})
	}
}

func TestConfigureGitHubTokenBrokerGHWrapperRouting(t *testing.T) {
	tests := []struct {
		name, envRepo, origin string
		args                  []string
		requests              []string
		wantError             bool
		wantWarning           bool
	}{
		{name: "long option", args: []string{"pr", "create", "--repo", "acme/other"}, envRepo: "acme/env", origin: "https://github.com/acme/origin", requests: []string{"acme/other"}},
		{name: "long option with equals", args: []string{"pr", "list", "--repo=github.com/acme/other"}, requests: []string{"acme/other"}},
		{name: "short option", args: []string{"issue", "list", "-R", "acme/other"}, requests: []string{"acme/other"}},
		{name: "attached short option", args: []string{"pr", "list", "-Racme/other"}, requests: []string{"acme/other"}},
		{name: "persistent option before subcommand", args: []string{"pr", "--repo", "acme/other", "list"}, requests: []string{"acme/other"}},
		{name: "clone https", args: []string{"repo", "clone", "https://github.com/acme/other.git", "local"}, requests: []string{"acme/other"}},
		{name: "https with URL parameters", args: []string{"repo", "view", "https://github.com/user_emu/other/?tab=readme#overview"}, requests: []string{"user_emu/other"}},
		{name: "clone scp", args: []string{"repo", "clone", "git@github.com:acme/other.git"}, requests: []string{"acme/other"}},
		{name: "view ssh", args: []string{"repo", "view", "--web", "ssh://git@github.com/acme/other.git/"}, requests: []string{"acme/other"}},
		{name: "view option value", args: []string{"repo", "view", "-q", "acme/ignore", "acme/other"}, requests: []string{"acme/other"}},
		{name: "api endpoint", args: []string{"api", "--method", "GET", "/repos/acme/other/issues?state=open"}, requests: []string{"acme/other"}},
		{name: "api field value", args: []string{"api", "-f", "repos/acme/ignore", "repos/acme/other"}, requests: []string{"acme/other"}},
		{name: "pull URL", args: []string{"pr", "view", "--jq", "--repo=acme/ignore", "https://github.com/acme/other/pull/42"}, requests: []string{"acme/other"}},
		{name: "issue URL", args: []string{"issue", "comment", "-b", "https://github.com/acme/ignore/issues/12", "https://github.com/acme/other/issues/42"}, requests: []string{"acme/other"}},
		{name: "body value", args: []string{"pr", "create", "--body", "-Racme/ignore", "--title=--repo=acme/ignore"}, requests: []string{""}},
		{name: "environment over origin", args: []string{"pr", "list"}, envRepo: "github.com/acme/env", origin: "git@github.com:acme/origin.git", requests: []string{"acme/env"}},
		{name: "placeholder uses origin", args: []string{"api", "repos/{owner}/{repo}/issues"}, origin: "git@github.com:acme/origin.git", requests: []string{"acme/origin"}},
		{name: "placeholder uses environment", args: []string{"api", "repos/{owner}/{repo}"}, envRepo: "acme/env", requests: []string{"acme/env"}},
		{name: "other host", args: []string{"pr", "list"}, origin: "https://elsewhere.test/acme/origin", requests: []string{""}},
		{name: "no origin", args: []string{"auth", "status"}, requests: []string{""}},
		{name: "explicit refusal", args: []string{"pr", "list", "--repo=acme/denied"}, requests: []string{"acme/denied"}, wantError: true},
		{name: "environment refusal", args: []string{"pr", "list"}, envRepo: "acme/denied", requests: []string{"acme/denied"}, wantError: true},
		{name: "origin refusal", args: []string{"pr", "list"}, origin: "https://github.com/acme/denied", requests: []string{"acme/denied", ""}, wantWarning: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := installGitHubBrokerTestScripts(t)
			dir := t.TempDir()
			git := exec.Command("git", "init", "-q", dir)
			if output, err := git.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, output)
			}
			if tt.origin != "" {
				git = exec.Command("git", "-C", dir, "remote", "add", "origin", tt.origin)
				if output, err := git.CombinedOutput(); err != nil {
					t.Fatalf("git remote add: %v: %s", err, output)
				}
			}
			cmd := exec.Command(filepath.Join(bin, "gh"), tt.args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GH_REPO="+tt.envRepo)
			output, err := cmd.CombinedOutput()
			if tt.wantError {
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 22 {
					t.Fatalf("want exit 22, got %v: %s", err, output)
				}
			} else if err != nil {
				t.Fatalf("wrapper: %v: %s", err, output)
			}
			if got := readGitHubBrokerTestFile(t, "BROKER_REQUESTS"); got != strings.Join(tt.requests, "\n")+"\n" {
				t.Errorf("broker requests = %q, want %q", got, tt.requests)
			}
			if tt.wantError || tt.wantWarning {
				for _, want := range []string{"repository=acme/denied", "HTTP 403", "repository is not allowed"} {
					if !strings.Contains(string(output), want) {
						t.Errorf("missing %q in diagnostics: %s", want, output)
					}
				}
			}
			if strings.Contains(string(output), "Warning:") != tt.wantWarning {
				t.Errorf("unexpected warning state: %s", output)
			}
			assertNoGitHubBrokerToken(t, output)
			if tt.wantError {
				if _, err := os.Stat(os.Getenv("GH_CAPTURE")); !os.IsNotExist(err) {
					t.Fatalf("gh ran despite explicit denial")
				}
				return
			}
			want := "broker-token\nbroker-token\n" + strings.Join(tt.args, "\n") + "\n"
			if got := readGitHubBrokerTestFile(t, "GH_CAPTURE"); got != want {
				t.Errorf("gh environment/arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestConfigureGitHubTokenBrokerCredentialHelperRefusal(t *testing.T) {
	bin := installGitHubBrokerTestScripts(t)
	cmd := exec.Command(filepath.Join(bin, "agentapi-github-credential"), "get")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=acme/denied.git\n\n")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 22 || len(output) != 0 {
		t.Fatalf("helper should exit 22 with empty stdout: %v: %s", err, output)
	}
	if !strings.Contains(stderr.String(), "repository=acme/denied HTTP 403: repository is not allowed") {
		t.Errorf("unexpected helper diagnostics: %s", stderr.String())
	}
	assertNoGitHubBrokerToken(t, []byte(stderr.String()))
	if got := readGitHubBrokerTestFile(t, "BROKER_REQUESTS"); got != "acme/denied\n" {
		t.Errorf("helper broker request = %q", got)
	}
}

func installGitHubBrokerTestScripts(t *testing.T) string {
	t.Helper()
	homeDir, fakeBin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("AGENTAPI_GITHUB_BROKER_SOCKET", "/fixture.sock")
	t.Setenv("AGENTAPI_GITHUB_BROKER_URL", "http://fixture/github-credentials")
	t.Setenv("AGENTAPI_GITHUB_BROKER_TOKEN", "lease-token")
	t.Setenv("BROKER_REQUESTS", filepath.Join(homeDir, "requests"))
	t.Setenv("GH_CAPTURE", filepath.Join(homeDir, "gh-capture"))
	for name, script := range map[string]string{
		"gh": `#!/bin/sh
printf '%s\n' "$GH_TOKEN" "$GH_ENTERPRISE_TOKEN" "$@" > "$GH_CAPTURE"
`,
		"curl": `#!/bin/sh
repository=""
for arg in "$@"; do
  case "$arg" in repository=*) repository=${arg#repository=} ;; esac
done
printf '%s\n' "$repository" >> "$BROKER_REQUESTS"
if [ "$repository" = acme/denied ]; then
  printf '%s\n' '{"message":"repository is not allowed","token":"hidden-error-token"}' 403
else
  printf '%s\n' '{"token":"broker-token"}' 200
fi
`,
	} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := configureGitHubTokenBroker(&SessionSettings{Env: map[string]string{
		"AGENTAPI_GITHUB_BROKER_SOCKET": "/fixture.sock",
	}}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(homeDir, ".local", "bin")
}

func readGitHubBrokerTestFile(t *testing.T, envName string) string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv(envName))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertNoGitHubBrokerToken(t *testing.T, output []byte) {
	t.Helper()
	for _, token := range []string{"broker-token", "lease-token", "hidden-error-token"} {
		if strings.Contains(string(output), token) {
			t.Errorf("diagnostics exposed a fixture token")
		}
	}
}

func TestConfigureGitHubTokenBrokerGHWrapperAuthenticatesGHES(t *testing.T) {
	homeDir := t.TempDir()
	fakeBin := t.TempDir()
	capturePath := filepath.Join(t.TempDir(), "gh-env")
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	realGH := filepath.Join(fakeBin, "gh")
	if err := os.WriteFile(realGH, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$GH_TOKEN\" \"$GH_ENTERPRISE_TOKEN\" > \"$GH_CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte("#!/bin/sh\nprintf '%s\\n' '{\"token\":\"broker-token\"}' 200\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	settings := &SessionSettings{Env: map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
		"GH_HOST":                      "git.example.test",
	}}
	if err := configureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}

	wrapperPath := filepath.Join(homeDir, ".local", "bin", "gh")
	dir := t.TempDir()
	for _, args := range [][]string{
		{"-C", dir, "init", "-q"},
		{"-C", dir, "remote", "add", "origin", "ssh://git@git.example.test:22/acme/widgets.git"},
	} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	cmd := exec.Command(wrapperPath, "pr", "list")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"AGENTAPI_GITHUB_BROKER_URL=https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN=lease-token",
		"GH_CAPTURE="+capturePath,
		"GH_HOST=git.example.test",
		"GH_REPO=",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("gh wrapper failed: %v: %s", err, output)
	}
	if got := string(output); !strings.Contains(got, "host=git.example.test repository=acme/widgets") {
		t.Fatalf("gh wrapper did not emit safe routing diagnostics: %s", got)
	}
	captured, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(captured), "broker-token\nbroker-token\n"; got != want {
		t.Fatalf("gh authentication environment = %q, want %q", got, want)
	}
}

func TestConfigureGitHubTokenBrokerUsesSessionHome(t *testing.T) {
	processHome := t.TempDir()
	sessionHome := t.TempDir()
	t.Setenv("HOME", processHome)

	settings := &SessionSettings{Env: map[string]string{
		"HOME":                         sessionHome,
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
	}}
	if err := configureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}

	helperPath := filepath.Join(sessionHome, ".local", "bin", "agentapi-github-credential")
	if _, err := os.Stat(helperPath); err != nil {
		t.Fatalf("credential helper was not written to the session home: %v", err)
	}
	gitConfig, err := os.ReadFile(filepath.Join(sessionHome, ".gitconfig"))
	if err != nil {
		t.Fatalf("global git config was not written to the session home: %v", err)
	}
	if content := string(gitConfig); !strings.Contains(content, helperPath) || !strings.Contains(content, "useHttpPath = true") {
		t.Fatalf("session git config does not enable the broker helper:\n%s", content)
	}
	if _, err := os.Stat(filepath.Join(processHome, ".gitconfig")); !os.IsNotExist(err) {
		t.Fatalf("process home git config was unexpectedly modified: %v", err)
	}
}

func TestConfigureGitHubTokenBrokerUsesProvisionerSocketWithoutLeaseInAgentEnv(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	settings := &SessionSettings{Env: map[string]string{
		"AGENTAPI_GITHUB_BROKER_SOCKET": "/tmp/ccplant/provisioner.sock",
	}}

	if err := configureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile(filepath.Join(homeDir, ".local", "bin", "agentapi-github-credential"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(helper)
	if !strings.Contains(content, `--unix-socket "$AGENTAPI_GITHUB_BROKER_SOCKET"`) {
		t.Fatalf("credential helper does not use provisioner socket:\n%s", content)
	}
	if !strings.Contains(content, `broker_url="${AGENTAPI_GITHUB_BROKER_URL:-http://localhost/github-credentials}"`) {
		t.Fatalf("credential helper does not default the local broker URL:\n%s", content)
	}
	if _, ok := settings.Env["AGENTAPI_GITHUB_BROKER_URL"]; ok {
		t.Fatal("agent environment unexpectedly requires a local broker URL")
	}
	if _, ok := settings.Env["AGENTAPI_GITHUB_BROKER_TOKEN"]; ok {
		t.Fatal("agent environment unexpectedly contains an upstream broker lease")
	}
}

func TestConfigureGitHubTokenBrokerRemovesDirectCredentials(t *testing.T) {
	directCredentials := []string{
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"GITHUB_PERSONAL_ACCESS_TOKEN", "GITHUB_APP_ID", "GITHUB_INSTALLATION_ID",
		"GITHUB_APP_PEM", "GITHUB_APP_PEM_PATH", "REPOSITORY_RESTRICTION",
	}
	settings := &SessionSettings{Env: map[string]string{
		"HOME":                         t.TempDir(),
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
		"GITHUB_API":                   "https://git.example.test/api/v3",
		"GITHUB_URL":                   "https://git.example.test",
		"GH_HOST":                      "git.example.test",
	}}
	for _, name := range directCredentials {
		settings.Env[name] = "stale-direct-credential"
		t.Setenv(name, "stale-direct-credential")
	}

	if err := configureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}
	for _, name := range directCredentials {
		if _, ok := settings.Env[name]; ok {
			t.Errorf("direct credential %s remains in session settings", name)
		}
		if _, ok := os.LookupEnv(name); ok {
			t.Errorf("direct credential %s remains in process environment", name)
		}
	}
	for name, want := range map[string]string{
		"GITHUB_API": "https://git.example.test/api/v3",
		"GITHUB_URL": "https://git.example.test",
		"GH_HOST":    "git.example.test",
	} {
		if got := settings.Env[name]; got != want {
			t.Errorf("routing environment %s = %q, want %q", name, got, want)
		}
	}
}

func TestSetupSettingsConfiguresGitHubBrokerWithoutPreloadedRepositories(t *testing.T) {
	homeDir := t.TempDir()
	compileOpts := DefaultCompileOptions()
	compileOpts.OutputDir = homeDir
	compileOpts.EnvFilePath = filepath.Join(homeDir, ".session", "env")
	compileOpts.StartupPath = filepath.Join(homeDir, ".session", "startup.sh")
	settings := &SessionSettings{Env: map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
	}}
	if err := SetupSettings(settings, SetupOptions{CompileOptions: compileOpts}); err != nil {
		t.Fatal(err)
	}
	if settings.Env["HOME"] != homeDir {
		t.Fatalf("HOME = %q, want %q", settings.Env["HOME"], homeDir)
	}
	helperPath := filepath.Join(homeDir, ".local", "bin", "agentapi-github-credential")
	if _, err := os.Stat(helperPath); err != nil {
		t.Fatalf("credential helper was not written to compile output home: %v", err)
	}
	gitConfig, err := os.ReadFile(filepath.Join(homeDir, ".gitconfig"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gitConfig), helperPath) {
		t.Fatalf("git config does not reference helper in compile output home: %s", gitConfig)
	}
}

func TestSetupSettingsRejectsIncompleteGitHubBrokerConfiguration(t *testing.T) {
	settings := &SessionSettings{Env: map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL": "https://broker.example.test/credentials",
	}}
	err := SetupSettings(settings, SetupOptions{CompileOptions: CompileOptions{OutputDir: t.TempDir()}})
	if err == nil || !strings.Contains(err.Error(), "broker URL and token must both be configured") {
		t.Fatalf("SetupSettings() error = %v, want incomplete broker configuration error", err)
	}
}

func TestSetupSettingsOverridesInheritedHomeWithCompileOutput(t *testing.T) {
	homeDir := t.TempDir()
	compileOpts := DefaultCompileOptions()
	compileOpts.OutputDir = homeDir
	compileOpts.EnvFilePath = filepath.Join(homeDir, ".session", "env")
	compileOpts.StartupPath = filepath.Join(homeDir, ".session", "startup.sh")
	settings := &SessionSettings{Env: map[string]string{"HOME": "/root"}}

	if err := SetupSettings(settings, SetupOptions{CompileOptions: compileOpts}); err != nil {
		t.Fatal(err)
	}
	if settings.Env["HOME"] != homeDir {
		t.Fatalf("HOME = %q, want compile output %q", settings.Env["HOME"], homeDir)
	}
}

func TestConfigureGitHubTokenBrokerRestoresHelperAfterGitConfigOverwrite(t *testing.T) {
	homeDir := t.TempDir()
	settings := &SessionSettings{Env: map[string]string{
		"HOME":                         homeDir,
		"AGENTAPI_GITHUB_BROKER_URL":   "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN": "lease-token",
	}}
	if err := ConfigureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}
	gitConfigPath := filepath.Join(homeDir, ".gitconfig")
	if err := os.WriteFile(gitConfigPath, []byte("[user]\n\tname = Example\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := ConfigureGitHubTokenBroker(settings); err != nil {
		t.Fatal(err)
	}
	gitConfig, err := os.ReadFile(gitConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(homeDir, ".local", "bin", "agentapi-github-credential")
	if content := string(gitConfig); !strings.Contains(content, "name = Example") || !strings.Contains(content, helperPath) {
		t.Fatalf("reapplied git config did not preserve user settings and restore helper:\n%s", content)
	}
}
