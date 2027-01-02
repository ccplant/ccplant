package services

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

type fakeSettingsRepository struct {
	settings map[string]*entities.Settings
}

type fakeUserFileRepository struct {
	portrepos.UserFileRepository
	files map[string][]*entities.UserFile
	err   error
}

func TestBuildSessionSettingsSignsAuthorizedTeamsForParentBroker(t *testing.T) {
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		ProvisionerToken: "parent-provisioner-key", PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
	))
	require.NoError(t, err)
	req := &entities.RunServerRequest{
		UserID: "user-1", Scope: entities.ScopeUser, ProfileAuthorizedTeamIDs: []string{"acme/platform"},
	}
	session := NewKubernetesSession("session-1", req, "deploy", "service", "pvc", "test-ns", 9000, nil, nil)

	got := manager.buildSessionSettings(context.Background(), session, req, nil)

	require.Equal(t, []string{"acme/platform"}, got.AuthorizedTeamIDs)
	require.Equal(t, deriveSessionTeamCapability("parent-provisioner-key", "session-1", []string{"acme/platform"}), got.AuthorizedTeamCapabilityToken)

	req.ProfileAPIRoleCapability = "parent-signed-profile-roles"
	req.Environment = map[string]string{"AGENTAPI_PROXY_ENDPOINT": "http://profile-env-override"}
	manager.k8sConfig.ProvisionerProxyURL = "http://parent-api:8080"
	got = manager.buildSessionSettings(context.Background(), session, req, nil)
	require.Equal(t, req.ProfileAPIRoleCapability, got.AuthorizedTeamCapabilityToken)
	require.Equal(t, "http://parent-api:8080", got.Env["AGENTAPI_PROXY_ENDPOINT"])
}

func TestBuildSessionSettings_ProjectsSelectedProfileSecrets(t *testing.T) {
	settings := entities.NewSettings("user-1")
	settings.SetSecretSettings([]entities.SecretSetting{
		{
			ID:     "selected",
			Values: map[string]string{"env-token": "env-value", "file-token": "file-value", "hidden": "excluded"},
			Projections: []entities.SecretProjection{
				{Key: "hidden", Type: "env", EnvName: "UNSELECTED_SECRET"},
				{Key: "env-token", Type: "env", EnvName: "PROJECTED_SECRET"},
				{Key: "file-token", Type: "file", Path: "/home/agentapi/.projected-secret", Permissions: "0400"},
			},
		},
		{
			ID:     "not-selected",
			Values: map[string]string{"env-token": "must-not-leak", "file-token": "must-not-leak"},
			Projections: []entities.SecretProjection{
				{Key: "env-token", Type: "env", EnvName: "UNSELECTED_SECRET"},
				{Key: "file-token", Type: "file", Path: "/home/agentapi/.unselected-secret"},
			},
		},
	})
	teamSettings := entities.NewSettings("acme/platform")
	teamSettings.SetSecretSettings([]entities.SecretSetting{{
		ID:          "team-selected",
		Values:      map[string]string{"token": "team-env-value"},
		Projections: []entities.SecretProjection{{Key: "token", Type: "env", EnvName: "TEAM_PROJECTED_SECRET"}},
	}})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
	))
	require.NoError(t, err)
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{"user-1": settings, "acme/platform": teamSettings}})
	req := &entities.RunServerRequest{
		UserID: "user-1", Scope: entities.ScopeUser, ProfileSecretIDs: []string{"selected", "team-selected"},
		ProfileSecretReferences: []entities.ProfileSecretReference{
			{SettingsName: "user-1", SecretID: "selected", Key: "env-token"},
			{SettingsName: "user-1", SecretID: "selected", Key: "file-token"},
			{SettingsName: "acme/platform", SecretID: "team-selected"},
		},
	}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	got := manager.buildSessionSettings(context.Background(), session, req, nil)

	if got.Env["PROJECTED_SECRET"] != "env-value" {
		t.Fatalf("projected environment value = %q, want env-value", got.Env["PROJECTED_SECRET"])
	}
	if _, ok := got.Env["UNSELECTED_SECRET"]; ok {
		t.Fatal("unselected profile secret was projected into the session environment")
	}
	if got.Env["TEAM_PROJECTED_SECRET"] != "team-env-value" {
		t.Fatalf("inherited team environment projection = %q, want team-env-value", got.Env["TEAM_PROJECTED_SECRET"])
	}
	foundFile := false
	for _, file := range got.Files {
		if file.Path == "/home/agentapi/.unselected-secret" {
			t.Fatal("unselected profile secret was projected into a session file")
		}
		if file.Path == "/home/agentapi/.projected-secret" {
			foundFile = true
			if file.Content != "file-value" || file.Permissions != "0400" {
				t.Fatalf("projected file = %#v", file)
			}
		}
	}
	if !foundFile {
		t.Fatal("selected profile secret was not projected into a session file")
	}
	require.Contains(t, got.UnsyncedFilePaths, "/home/agentapi/.projected-secret")
}

func (r *fakeUserFileRepository) ForSession(ctx context.Context, session, owner string, grant auth.UserFileUseGrant) ([]*entities.UserFile, error) {
	if !grant.Matches(ctx, session, owner) {
		return nil, portrepos.ErrUserFileDenied
	}
	return r.files[owner], r.err
}

func TestBuildSessionSettings_UserFilesComeFromInjectedRepository(t *testing.T) {
	sessionClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-user-files-test-user", Namespace: "test-ns"},
			Data: map[string][]byte{
				"0.path":    []byte("/stale/file"),
				"0.content": []byte("stale"),
			},
		},
	)
	wantFile := entities.NewUserFile("file-1", "GCP key", "/opt/gcp/cred.json", "kv-content", "0600")
	userFileRepo := &fakeUserFileRepository{files: map[string][]*entities.UserFile{"test-user": {wantFile}}}

	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), sessionClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.SetUserFileRepository(userFileRepo)
	req := &entities.RunServerRequest{UserID: "test-user", Scope: entities.ScopeUser}
	session := NewKubernetesSession("test-session", req,
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	if got := manager.buildSessionSettings(context.Background(), session, req, nil); len(got.Files) != 0 {
		t.Fatal("unauthenticated request received user files")
	}
	require.NotContains(t, logs.String(), "user_files_embedded=")
	settings := manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)
	require.Contains(t, logs.String(), "[K8S_SESSION] user_files_embedded=1\n")
	if len(settings.Files) != 1 {
		t.Fatalf("managed files count = %d, want 1", len(settings.Files))
	}
	if got := settings.Files[0]; got.Path != "/opt/gcp/cred.json" || got.Content != "kv-content" || got.Permissions != "0600" {
		t.Fatalf("managed file = %#v, want injected repository file", got)
	}

	userFileRepo.files = nil
	manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)
	require.Contains(t, logs.String(), "[K8S_SESSION] user_files_embedded=0\n")

	logs.Reset()
	userFileRepo.err = fmt.Errorf("private repository detail")
	manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)
	require.Contains(t, logs.String(), "[K8S_SESSION] Warning: user_files_load_failed\n")
	require.NotContains(t, logs.String(), "private repository detail")
	require.NotContains(t, logs.String(), "user_files_embedded=")
}

func TestBuildSessionSettings_TeamScopeUsesSessionUserCredentialsWhenSelected(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-test-user", Namespace: "test-ns"},
			Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
				Path:    sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth],
				Content: `{"tokens":{"access_token":"user-token"}}`,
			}}),
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-org-team-a", Namespace: "test-ns", Annotations: map[string]string{"agentapi.proxy/credentials-name": "org/team-a"}},
			Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
				Path:    sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth],
				Content: `{"tokens":{"access_token":"team-token"}}`,
			}}),
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"
	session := NewKubernetesSession("test-session", &entities.RunServerRequest{UserID: "test-user"},
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(credentialAllocationFixture(&entities.RunServerRequest{UserID: "test-user"}), session, &entities.RunServerRequest{
		UserID:           "test-user",
		Scope:            entities.ScopeTeam,
		TeamID:           "org/team-a",
		CredentialSource: "session_user",
	}, nil)

	if len(settings.Files) != 1 {
		t.Fatalf("managed files count = %d, want 1", len(settings.Files))
	}
	if got := settings.Files[0].Content; got != `{"tokens":{"access_token":"user-token"}}` {
		t.Fatalf("credential content = %q, want session user's credentials", got)
	}
}

func TestBuildSessionSettings_PersonalTeamProfileKeepsTeamSettingsAndUsesPersonalAuth(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-test-user", Namespace: "test-ns"},
			Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
				Path: sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth], Content: `{"owner":"personal"}`,
			}}),
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-org-team-a", Namespace: "test-ns", Annotations: map[string]string{"agentapi.proxy/credentials-name": "org/team-a"}},
			Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
				Path: sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth], Content: `{"owner":"team"}`,
			}}),
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000, PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	require.NoError(t, err)
	manager.namespace = "test-ns"
	teamSettings := entities.NewSettings("org/team-a")
	teamSettings.SetEnvVars(map[string]string{"TEAM_ONLY": "team"})
	teamSettings.SetAuthMode(entities.AuthModeOAuth)
	teamSettings.SetClaudeCodeOAuthToken("team-oauth")
	personalSettings := entities.NewSettings("test-user")
	personalSettings.SetEnvVars(map[string]string{"PERSONAL_ONLY": "personal"})
	personalSettings.SetAuthMode(entities.AuthModeOAuth)
	personalSettings.SetClaudeCodeOAuthToken("personal-oauth")
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{
		"org/team-a": teamSettings, "test-user": personalSettings,
	}})

	req := &entities.RunServerRequest{
		UserID: "test-user", Scope: entities.ScopeUser, SettingsTeamID: "org/team-a", CredentialSource: "session_user",
	}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)
	require.Len(t, settings.Files, 1)
	require.JSONEq(t, `{"owner":"personal"}`, settings.Files[0].Content)
	require.Equal(t, "team", settings.Env["TEAM_ONLY"])
	require.Equal(t, "personal", settings.Env["PERSONAL_ONLY"])
	require.Equal(t, "personal-oauth", settings.Env["CLAUDE_CODE_OAUTH_TOKEN"])
}

func TestBuildSessionSettings_EmbedsProfileFilesForTeamScope(t *testing.T) {
	sessionClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), sessionClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"
	req := &entities.RunServerRequest{
		UserID: "test-user", Scope: entities.ScopeTeam, TeamID: "org/team-a",
		ProfileFiles: []sessionsettings.ManagedFile{{
			Path:        "/home/agentapi/.ssh/id_ed25519",
			Content:     "private-key",
			Permissions: "0600",
		}},
	}
	session := NewKubernetesSession("test-session", req,
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	if len(settings.Files) != 1 {
		t.Fatalf("managed files count = %d, want 1", len(settings.Files))
	}
	if got := settings.Files[0]; got.Path != "/home/agentapi/.ssh/id_ed25519" || got.Content != "private-key" || got.Permissions != "0600" {
		t.Fatalf("profile file = %#v", got)
	}
}

func TestBuildSessionSettings_GitHubSenderCredentialsFallBackToTeam(t *testing.T) {
	tests := []struct {
		name               string
		triggeredUserID    string
		includeUserSecret  bool
		wantCredentialBody string
	}{
		{
			name:               "uses triggered user credentials when present",
			triggeredUserID:    "github-user",
			includeUserSecret:  true,
			wantCredentialBody: `{"tokens":{"access_token":"triggered-token"}}`,
		},
		{
			name:               "falls back when triggered user credentials are missing",
			triggeredUserID:    "github-user",
			wantCredentialBody: `{"tokens":{"access_token":"team-token"}}`,
		},
		{
			name:               "falls back when triggered user is unresolved",
			wantCredentialBody: `{"tokens":{"access_token":"team-token"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects := []runtime.Object{
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
				&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-org-team-a", Namespace: "test-ns", Annotations: map[string]string{"agentapi.proxy/credentials-name": "org/team-a"}},
					Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
						Path: sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth], Content: `{"tokens":{"access_token":"team-token"}}`,
					}}),
				},
			}
			if tt.includeUserSecret {
				objects = append(objects, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-github-user", Namespace: "test-ns"},
					Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
						Path: sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth], Content: tt.wantCredentialBody,
					}}),
				})
			}

			k8sClient := fake.NewSimpleClientset(objects...)
			cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
				Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000, PVCEnabled: boolPtrForTest(false),
			}}
			manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
			if err != nil {
				t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
			}
			manager.namespace = "test-ns"
			req := &entities.RunServerRequest{
				UserID: "webhook-owner", TriggeredUserID: tt.triggeredUserID,
				Scope: entities.ScopeTeam, TeamID: "org/team-a", CredentialSource: "github_sender",
			}
			session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
			settings := manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)
			if len(settings.Files) != 1 {
				t.Fatalf("managed files count = %d, want 1", len(settings.Files))
			}
			if got := settings.Files[0].Content; got != tt.wantCredentialBody {
				t.Fatalf("credential content = %q, want %q", got, tt.wantCredentialBody)
			}
		})
	}
}

func TestBuildSessionSettings_GitHubSenderAuthAndEnvironmentOverrideTeam(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	teamSettings := entities.NewSettings("org/team-a")
	teamSettings.SetEnvVars(map[string]string{"SHARED": "team", "TEAM_ONLY": "team-value"})
	teamSettings.SetAuthMode(entities.AuthModeBedrock)
	senderSettings := entities.NewSettings("github-user")
	senderSettings.SetEnvVars(map[string]string{"SHARED": "sender", "SENDER_ONLY": "sender-value"})
	senderSettings.SetAuthMode(entities.AuthModeOAuth)
	senderSettings.SetClaudeCodeOAuthToken("sender-oauth-token")
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{
		"org/team-a":  teamSettings,
		"github-user": senderSettings,
	}})

	req := &entities.RunServerRequest{
		UserID: "webhook-owner", TriggeredUserID: "github-user",
		Scope: entities.ScopeTeam, TeamID: "org/team-a", CredentialSource: "github_sender",
	}
	session := NewKubernetesSession("test-session", req,
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(credentialAllocationFixture(req), session, req, nil)

	for key, want := range map[string]string{
		"SHARED": "sender", "TEAM_ONLY": "team-value", "SENDER_ONLY": "sender-value",
		"CLAUDE_CODE_USE_BEDROCK": "0", "CLAUDE_CODE_OAUTH_TOKEN": "sender-oauth-token",
	} {
		if got := settings.Env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestBuildSessionSettings_ProfileEnvironmentOverridesTeamBedrockAndRequestOverridesProfile(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	teamSettings := entities.NewSettings("org/team-a")
	teamSettings.SetEnvVars(map[string]string{"SHARED": "team", "TEAM_ONLY": "team-value"})
	teamSettings.SetAuthMode(entities.AuthModeBedrock)
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("team-model")
	teamSettings.SetBedrock(bedrock)
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{
		"org/team-a": teamSettings,
	}})

	req := &entities.RunServerRequest{
		UserID: "test-user", Scope: entities.ScopeTeam, TeamID: "org/team-a",
		ProfileEnvironment: map[string]string{
			"CLAUDE_CODE_USE_BEDROCK": "0", "ANTHROPIC_MODEL": "profile-model",
			"SHARED": "profile", "PROFILE_ONLY": "profile-value",
		},
		Environment: map[string]string{"SHARED": "request"},
	}
	session := NewKubernetesSession("test-session", req,
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	for key, want := range map[string]string{
		"CLAUDE_CODE_USE_BEDROCK": "0", "ANTHROPIC_MODEL": "profile-model",
		"TEAM_ONLY": "team-value", "PROFILE_ONLY": "profile-value", "SHARED": "request",
	} {
		if got := settings.Env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestBuildSessionSettings_WritesBedrockStaticCredentialsAsProfile(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	userSettings := entities.NewSettings("test-user")
	userSettings.SetAuthMode(entities.AuthModeBedrock)
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("arn:aws:bedrock:ap-northeast-1:123456789012:inference-profile/example")
	bedrock.SetAccessKeyID("AKIATEST")
	bedrock.SetSecretAccessKey("secret/key")
	userSettings.SetBedrock(bedrock)
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{
		"test-user": userSettings,
	}})

	req := &entities.RunServerRequest{UserID: "test-user", AgentType: "claude-acp"}
	session := NewKubernetesSession("test-session", req,
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	if settings.Env["AWS_PROFILE"] != bedrockAWSProfile || settings.Env["AWS_SHARED_CREDENTIALS_FILE"] != bedrockCredentialsFile || settings.Env["AWS_CONFIG_FILE"] != bedrockConfigFile {
		t.Fatalf("Bedrock profile environment was not configured: %#v", settings.Env)
	}
	if _, exists := settings.Env["AWS_REGION"]; exists {
		t.Fatal("AWS_REGION must not remain in the session environment")
	}
	if _, exists := settings.Env["AWS_ACCESS_KEY_ID"]; exists {
		t.Fatal("AWS_ACCESS_KEY_ID must not remain in the session environment")
	}
	if len(settings.Files) != 2 {
		t.Fatalf("managed files count = %d, want 2", len(settings.Files))
	}
	if got := settings.Files[0]; got.Path != bedrockCredentialsFile || got.Permissions != "0600" || got.Content != "[bedrock]\naws_access_key_id = AKIATEST\naws_secret_access_key = secret/key\n" {
		t.Fatalf("Bedrock credentials file = %#v", got)
	}
	if got := settings.Files[1]; got.Path != bedrockConfigFile || got.Permissions != "0600" || got.Content != "[profile bedrock]\nregion = ap-northeast-1\n" {
		t.Fatalf("Bedrock config file = %#v", got)
	}
}

func TestBuildSessionSettings_MergesSettingsAndProfileSkills(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000, PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"
	userSettings := entities.NewSettings("test-user")
	userSettings.SetSkills([]string{"org/settings-skills", "org/shared"})
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{"test-user": userSettings}})

	req := &entities.RunServerRequest{
		UserID: "test-user", Scope: entities.ScopeUser,
		ProfileSkills: []string{"org/shared", "org/profile-skills"},
	}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	got, ok := settings.Claude.SettingsJSON["skills"].([]string)
	if !ok {
		t.Fatalf("skills type = %T", settings.Claude.SettingsJSON["skills"])
	}
	want := []string{"org/profile-skills", "org/settings-skills", "org/shared"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("skills = %#v, want %#v", got, want)
	}
}

func (r *fakeSettingsRepository) Save(ctx context.Context, settings *entities.Settings) error {
	r.settings[settings.Name()] = settings
	return nil
}

func (r *fakeSettingsRepository) FindByName(ctx context.Context, name string) (*entities.Settings, error) {
	settings, ok := r.settings[name]
	if !ok {
		return nil, fmt.Errorf("settings not found: %s", name)
	}
	return settings, nil
}

func (r *fakeSettingsRepository) Delete(ctx context.Context, name string) error {
	delete(r.settings, name)
	return nil
}

func (r *fakeSettingsRepository) Exists(ctx context.Context, name string) (bool, error) {
	_, ok := r.settings[name]
	return ok, nil
}

func (r *fakeSettingsRepository) List(ctx context.Context) ([]*entities.Settings, error) {
	result := make([]*entities.Settings, 0, len(r.settings))
	for _, settings := range r.settings {
		result = append(result, settings)
	}
	return result, nil
}

func TestBuildSessionSettings_TeamSettingsUsesRepositoryEnvVars(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{
		KubernetesSession: config.KubernetesSessionConfig{
			Namespace:     "test-ns",
			Image:         "test-image:latest",
			BasePort:      9000,
			PVCEnabled:    boolPtrForTest(false),
			CPURequest:    "100m",
			CPULimit:      "1",
			MemoryRequest: "128Mi",
			MemoryLimit:   "512Mi",
		},
	}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	teamSettings := entities.NewSettings("org/team-a")
	teamSettings.SetEnvVars(map[string]string{"SECRET_TOKEN": "decrypted-secret"})
	manager.SetSettingsRepository(&fakeSettingsRepository{
		settings: map[string]*entities.Settings{
			"org/team-a": teamSettings,
		},
	})

	// This is the shape written by KubernetesSettingsRepository when env vars are
	// encrypted. The session manager must not rely on this raw JSON for team/user
	// settings because SettingsPatch intentionally has no decryptor.
	_, err = k8sClient.CoreV1().Secrets("test-ns").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-settings-org-team-a", Namespace: "test-ns"},
		Data: map[string][]byte{
			"settings.json": []byte(`{
				"name": "org/team-a",
				"encrypted_env_vars": {
					"SECRET_TOKEN": {
						"v": "ciphertext",
						"alg": "aes-256-gcm",
						"kid": "sha256:test",
						"at": "2026-06-10T00:00:00Z",
						"ver": "v1"
					}
				}
			}`),
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create settings secret: %v", err)
	}

	session := NewKubernetesSession(
		"test-session",
		&entities.RunServerRequest{UserID: "test-user"},
		"test-deploy",
		"agentapi-session-test-svc",
		"test-pvc",
		"test-ns",
		9000,
		nil,
		nil,
	)
	req := &entities.RunServerRequest{
		UserID: "test-user",
		Scope:  entities.ScopeTeam,
		TeamID: "org/team-a",
	}

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	if got := settings.Env["SECRET_TOKEN"]; got != "decrypted-secret" {
		t.Fatalf("SECRET_TOKEN = %q, want decrypted-secret", got)
	}
}

func TestBuildSessionSettings_TeamGitHubInstallationIDCreatesInitialToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemData := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v3/app/installations/4242/access_tokens" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"team-installation-token"}`))
	}))
	defer api.Close()
	t.Setenv("GITHUB_API", api.URL+"/")

	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "github-auth", Namespace: "test-ns"},
			Data: map[string][]byte{
				"GITHUB_APP_ID":  []byte("1234"),
				"GITHUB_APP_PEM": pemData,
				"GITHUB_TOKEN":   []byte("shared-token"),
			},
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace:        "test-ns",
		Image:            "test-image:latest",
		BasePort:         9000,
		PVCEnabled:       boolPtrForTest(false),
		GitHubSecretName: "github-auth",
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	manager.namespace = "test-ns"
	teamSettings := entities.NewSettings("org/team-a")
	teamSettings.SetGitHubAppInstallationID("4242")
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{
		"org/team-a": teamSettings,
	}})

	session := NewKubernetesSession("test-session", &entities.RunServerRequest{UserID: "test-user"},
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, &entities.RunServerRequest{
		UserID: "test-user",
		Scope:  entities.ScopeTeam,
		TeamID: "org/team-a",
	}, nil)

	if got := settings.Env["GITHUB_TOKEN"]; got != "team-installation-token" {
		t.Fatalf("GITHUB_TOKEN = %q, want team installation token", got)
	}
	if got := settings.Env["GITHUB_INSTALLATION_ID"]; got != "4242" {
		t.Fatalf("GITHUB_INSTALLATION_ID = %q, want 4242", got)
	}
}

func TestBuildSessionSettings_InheritsGitHubAppEnvironment(t *testing.T) {
	t.Setenv("GITHUB_APP_ID", "12345")
	t.Setenv("GITHUB_INSTALLATION_ID", "67890")
	t.Setenv("GITHUB_APP_PEM", "test-pem")
	t.Setenv("GITHUB_API", "https://ghe.example.com/api/v3")
	t.Setenv("GITHUB_URL", "https://ghe.example.com")

	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace:  "test-ns",
		Image:      "test-image:latest",
		BasePort:   9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	manager.namespace = "test-ns"
	req := &entities.RunServerRequest{UserID: "test-user"}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	want := map[string]string{
		"GITHUB_APP_ID":          "12345",
		"GITHUB_INSTALLATION_ID": "67890",
		"GITHUB_APP_PEM":         "test-pem",
		"GITHUB_API":             "https://ghe.example.com/api/v3",
		"GITHUB_URL":             "https://ghe.example.com",
	}
	for key, expected := range want {
		if got := settings.Env[key]; got != expected {
			t.Errorf("settings.Env[%q] = %q, want %q", key, got, expected)
		}
	}
}

func TestBuildSessionSettings_GitHubTokenExcludesInheritedAppCredentials(t *testing.T) {
	t.Setenv("GITHUB_APP_ID", "12345")
	t.Setenv("GITHUB_APP_PEM", "test-pem")

	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}})
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace:  "test-ns",
		Image:      "test-image:latest",
		BasePort:   9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	manager.namespace = "test-ns"
	req := &entities.RunServerRequest{UserID: "test-user", GithubToken: "request-token"}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	if got := settings.Env["GITHUB_TOKEN"]; got != "request-token" {
		t.Fatalf("GITHUB_TOKEN = %q, want request-token", got)
	}
	if _, ok := settings.Env["GITHUB_APP_ID"]; ok {
		t.Error("GITHUB_APP_ID should not be inherited when a request token is provided")
	}
	if _, ok := settings.Env["GITHUB_APP_PEM"]; ok {
		t.Error("GITHUB_APP_PEM should not be inherited when a request token is provided")
	}
}

func TestBuildSessionSettings_BrokerExcludesDirectGitHubCredentials(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "github-auth", Namespace: "test-ns"},
			Data: map[string][]byte{
				"GITHUB_APP_ID":          []byte("12345"),
				"GITHUB_APP_PEM":         []byte("stale-pem"),
				"GITHUB_INSTALLATION_ID": []byte("67890"),
				"GITHUB_TOKEN":           []byte("stale-token"),
				"REPOSITORY_RESTRICTION": []byte("true"),
			},
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace:              "test-ns",
		Image:                  "test-image:latest",
		BasePort:               9000,
		PVCEnabled:             boolPtrForTest(false),
		GitHubSecretName:       "github-auth",
		GitHubConfigSecretName: "github-config",
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	manager.namespace = "test-ns"
	req := &entities.RunServerRequest{UserID: "test-user", Environment: map[string]string{
		"AGENTAPI_GITHUB_BROKER_URL":    "https://broker.example.test/credentials",
		"AGENTAPI_GITHUB_BROKER_TOKEN":  "lease-token",
		"AGENTAPI_GITHUB_CONNECTION_ID": "connection-1",
		"GITHUB_API":                    "https://git.example.test/api/v3",
		"GITHUB_URL":                    "https://git.example.test",
		"GH_HOST":                       "git.example.test",
	}}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	for _, name := range []string{
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"GITHUB_PERSONAL_ACCESS_TOKEN", "GITHUB_APP_ID", "GITHUB_INSTALLATION_ID",
		"GITHUB_APP_PEM", "GITHUB_APP_PEM_PATH", "REPOSITORY_RESTRICTION",
	} {
		if _, ok := settings.Env[name]; ok {
			t.Errorf("direct credential %s remains in brokered provision settings", name)
		}
	}
	if got := settings.Env["AGENTAPI_GITHUB_BROKER_TOKEN"]; got != "lease-token" {
		t.Errorf("broker token = %q, want lease-token", got)
	}
	if settings.Github == nil || settings.Github.SecretName != "" || settings.Github.ConfigSecretName != "github-config" {
		t.Errorf("Github = %+v, want config-only github-config", settings.Github)
	}
}

func TestBuildSessionSettings_LoadsGitHubConfigSecretWithoutAuthentication(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "github-config", Namespace: "test-ns"},
			Data: map[string][]byte{
				"GITHUB_API": []byte("https://ghe.example.com/api/v3"),
				"GITHUB_URL": []byte("https://ghe.example.com"),
			},
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace:              "test-ns",
		Image:                  "test-image:latest",
		BasePort:               9000,
		PVCEnabled:             boolPtrForTest(false),
		GitHubConfigSecretName: "github-config",
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	req := &entities.RunServerRequest{UserID: "test-user"}
	session := NewKubernetesSession("test-session", req, "test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)

	if got := settings.Env["GITHUB_API"]; got != "https://ghe.example.com/api/v3" {
		t.Errorf("GITHUB_API = %q", got)
	}
	if got := settings.Env["GITHUB_URL"]; got != "https://ghe.example.com" {
		t.Errorf("GITHUB_URL = %q", got)
	}
	if settings.Github == nil || settings.Github.SecretName != "" || settings.Github.ConfigSecretName != "github-config" {
		t.Errorf("Github = %+v, want config-only github-config", settings.Github)
	}
}

func TestBuildSessionSettings_CodexACPDisablesNestedSandbox(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{
		KubernetesSession: config.KubernetesSessionConfig{
			Namespace:     "test-ns",
			Image:         "test-image:latest",
			BasePort:      9000,
			PVCEnabled:    boolPtrForTest(false),
			CPURequest:    "100m",
			CPULimit:      "1",
			MemoryRequest: "128Mi",
			MemoryLimit:   "512Mi",
		},
	}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	req := &entities.RunServerRequest{
		UserID:    "test-user",
		AgentType: "codex-acp",
	}
	session := NewKubernetesSession(
		"test-session",
		req,
		"test-deploy",
		"agentapi-session-test-svc",
		"test-pvc",
		"test-ns",
		9000,
		nil,
		nil,
	)

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	if got := settings.Env["INITIAL_AGENT_MODE"]; got != "agent-full-access" {
		t.Fatalf("INITIAL_AGENT_MODE = %q, want agent-full-access", got)
	}
	if !strings.Contains(settings.Codex.ConfigTOML, `sandbox_mode = "danger-full-access"`) {
		t.Fatalf("Codex config does not disable the nested sandbox: %q", settings.Codex.ConfigTOML)
	}
	if !strings.Contains(settings.Codex.ConfigTOML, `check_for_update_on_startup = false`) {
		t.Fatalf("Codex config does not disable startup update checks: %q", settings.Codex.ConfigTOML)
	}
}

func TestBuildSessionSettings_PiConfiguresCloudProvider(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "test-ns"},
	})
	cfg := &config.Config{
		KubernetesSession: config.KubernetesSessionConfig{
			Namespace:     "test-ns",
			Image:         "test-image:latest",
			BasePort:      9000,
			PVCEnabled:    boolPtrForTest(false),
			CPURequest:    "100m",
			CPULimit:      "1",
			MemoryRequest: "128Mi",
			MemoryLimit:   "512Mi",
		},
	}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"

	session := NewKubernetesSession(
		"test-session",
		&entities.RunServerRequest{UserID: "test-user"},
		"test-deploy",
		"agentapi-session-test-svc",
		"test-pvc",
		"test-ns",
		9000,
		nil,
		nil,
	)
	req := &entities.RunServerRequest{
		UserID:       "test-user",
		AgentType:    "pi",
		Environment:  map[string]string{"OPENAI_API_KEY": "openai-key"},
		PiConnection: &modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://ollama.com/v1", Model: "qwen3-coder", Authentication: "none"},
	}

	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	if _, ok := settings.Env["OLLAMA_API_KEY"]; ok {
		t.Fatalf("OLLAMA_API_KEY should not be synthesized")
	}
	if got := settings.Env["PI_ACP_PI_COMMAND"]; got != "pi" {
		t.Fatalf("PI_ACP_PI_COMMAND = %q", got)
	}
	if got := settings.Pi.SettingsJSON["defaultProvider"]; got != "ccplant" {
		t.Fatalf("defaultProvider = %v", got)
	}
	if got := settings.Pi.SettingsJSON["defaultModel"]; got != "qwen3-coder" {
		t.Fatalf("defaultModel = %v", got)
	}
	provider := settings.Pi.ModelsJSON["providers"].(map[string]interface{})["ccplant"].(map[string]interface{})
	if provider["baseUrl"] != "https://ollama.com/v1" || provider["apiKey"] != "none" {
		t.Fatalf("unexpected provider: %#v", provider)
	}
	if settings.Startup.PreScript == "" {
		t.Fatalf("expected pi startup pre-script")
	}
	if strings.Contains(settings.Startup.PreScript, "pi-cloud") {
		t.Fatalf("pi cloud extension must not be installed")
	}
	if !strings.Contains(settings.Startup.PreScript, "node_modules/pi-mcp-adapter") {
		t.Fatalf("expected pi pre-script to skip pi-mcp-adapter install when package is baked into the image")
	}
}

func TestBuildPiConfigUsesStructuredConnection(t *testing.T) {
	window := int64(999424)
	outputLimit := int64(393216)
	got := buildPiConfig(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://ollama.com/v1", Model: "glm-5.2:cloud", Authentication: "api_key", APIKey: "secret", ContextWindow: &window, MaxOutputTokens: &outputLimit})
	provider := got.ModelsJSON["providers"].(map[string]interface{})["ccplant"].(map[string]interface{})
	model := provider["models"].([]interface{})[0].(map[string]interface{})
	require.Equal(t, "secret", provider["apiKey"])
	require.Equal(t, int64(999424), model["contextWindow"])
	require.Equal(t, outputLimit, model["maxTokens"])
	require.Equal(t, map[string]interface{}{"maxTokensField": "max_tokens"}, model["compat"])
	require.Equal(t, map[string]interface{}{"max_tokens": outputLimit}, model["samplingParams"])
	require.Equal(t, "ccplant", got.SettingsJSON["defaultProvider"])
	require.Equal(t, "glm-5.2:cloud", got.SettingsJSON["defaultModel"])
}

// fakeCredentialsRepository is a test CredentialsRepository that returns
// canned managed files for a given name.
type fakeCredentialsRepository struct {
	filesByName map[string][]sessionsettings.ManagedFile
	errByName   map[string]error
}

func (f *fakeCredentialsRepository) Save(ctx context.Context, c *entities.Credentials) error {
	return nil
}
func (f *fakeCredentialsRepository) FindByName(ctx context.Context, name string) (*entities.Credentials, error) {
	if err, ok := f.errByName[name]; ok {
		return nil, err
	}
	files, ok := f.filesByName[name]
	if !ok {
		return nil, fmt.Errorf("credentials not found: %s", name)
	}
	creds := entities.NewCredentials(name, nil)
	creds.SetFiles(files)
	return creds, nil
}
func (f *fakeCredentialsRepository) Delete(ctx context.Context, name string) error { return nil }
func (f *fakeCredentialsRepository) Exists(ctx context.Context, name string) (bool, error) {
	_, ok := f.filesByName[name]
	return ok, nil
}
func (f *fakeCredentialsRepository) List(ctx context.Context) ([]*entities.Credentials, error) {
	return nil, nil
}

// TestBuildSessionSettings_CredentialsRepoMergesKVAndLegacySecret verifies that
// managed credential files are read from the credentials repository (KV store)
// and that legacy files only present in the agentapi-agent-files-* Kubernetes
// Secret are merged in so they are not lost during the KV transition.
func TestBuildSessionSettings_CredentialsRepoMergesKVAndLegacySecret(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-agent-files-test-user", Namespace: "test-ns"},
			Data: sessionsettings.FilesToSecretData([]sessionsettings.ManagedFile{{
				Path:    sessionsettings.ManagedFileTypes[sessionsettings.FileTypeClaudeCredentials],
				Content: `{"legacy":"claude-credentials"}`,
			}}),
		},
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"
	manager.SetCredentialsRepository(&fakeCredentialsRepository{
		filesByName: map[string][]sessionsettings.ManagedFile{
			"test-user": {{
				Path:    sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth],
				Content: `{"tokens":{"access_token":"codex-token"}}`,
			}},
		},
	})

	session := NewKubernetesSession("test-session", &entities.RunServerRequest{UserID: "test-user"},
		"test-deploy", "test-service", "test-pvc", "test-ns", 9000, nil, nil)
	settings := manager.buildSessionSettings(credentialAllocationFixture(&entities.RunServerRequest{UserID: "test-user"}), session, &entities.RunServerRequest{
		UserID: "test-user",
	}, nil)

	byPath := map[string]string{}
	for _, f := range settings.Files {
		byPath[f.Path] = f.Content
	}
	if got, ok := byPath[sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth]]; !ok || got != `{"tokens":{"access_token":"codex-token"}}` {
		t.Fatalf("codex auth.json from KV missing or wrong: %#v", byPath)
	}
	if got, ok := byPath[sessionsettings.ManagedFileTypes[sessionsettings.FileTypeClaudeCredentials]]; !ok || got != `{"legacy":"claude-credentials"}` {
		t.Fatalf("legacy claude credentials from K8s Secret missing or wrong: %#v", byPath)
	}
}

// TestResolveAutoAgentType_CredentialsRepoCodexAuth verifies that auto agent
// type resolution reads ~/.codex/auth.json from the credentials repository
// (KV store) instead of only the Kubernetes Secret.
func TestResolveAutoAgentType_CredentialsRepoCodexAuth(t *testing.T) {
	k8sClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}},
		// No agentapi-agent-files Secret exists in K8s; the credential is only in KV.
	)
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test-ns", Image: "test-image:latest", BasePort: 9000,
		PVCEnabled: boolPtrForTest(false),
	}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("NewKubernetesSessionManagerWithClient() error = %v", err)
	}
	manager.namespace = "test-ns"
	manager.SetCredentialsRepository(&fakeCredentialsRepository{
		filesByName: map[string][]sessionsettings.ManagedFile{
			"test-user": {{
				Path:    sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth],
				Content: `{"tokens":{"access_token":"codex-token"}}`,
			}},
		},
	})

	got := manager.resolveAutoAgentType(credentialAllocationFixture(&entities.RunServerRequest{UserID: "test-user"}), &entities.RunServerRequest{
		UserID:    "test-user",
		AgentType: "auto",
	})
	if got != "codex-acp" {
		t.Fatalf("resolveAutoAgentType = %q, want codex-acp", got)
	}
}

func TestResolveAutoAgentType_UsesTeamDefaultWhenAgentTypeIsOmitted(t *testing.T) {
	teamSettings := entities.NewSettings("org/team")
	teamSettings.SetDefaultAgentType("codex-acp")
	manager := &KubernetesSessionManager{
		settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{
			"org/team": teamSettings,
		}},
	}

	got := manager.resolveAutoAgentType(context.Background(), &entities.RunServerRequest{
		Scope:  entities.ScopeTeam,
		TeamID: "org/team",
	})
	if got != "codex-acp" {
		t.Fatalf("resolveAutoAgentType = %q, want codex-acp", got)
	}
}

func TestResolveAutoAgentType_UsesPersonalDefaultWhenAgentTypeIsOmitted(t *testing.T) {
	personalSettings := entities.NewSettings("test-user")
	personalSettings.SetDefaultAgentType("codex-acp")
	manager := &KubernetesSessionManager{
		settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{
			"test-user": personalSettings,
		}},
	}

	got := manager.resolveAutoAgentType(context.Background(), &entities.RunServerRequest{
		Scope:  entities.ScopeUser,
		UserID: "test-user",
	})
	if got != "codex-acp" {
		t.Fatalf("resolveAutoAgentType = %q, want codex-acp", got)
	}
}

func TestResolveAutoAgentType_DefaultsToAutoWhenAgentTypeIsOmitted(t *testing.T) {
	manager := &KubernetesSessionManager{}

	got := manager.resolveAutoAgentType(context.Background(), &entities.RunServerRequest{})
	if got != "claude-acp" {
		t.Fatalf("resolveAutoAgentType = %q, want claude-acp", got)
	}
}

func TestBuildSessionSettings_ProfileAuthOverridesCompatible(t *testing.T) {
	k8sClient := fake.NewSimpleClientset()
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{Namespace: "test-ns", Image: "test-image", BasePort: 9000, PVCEnabled: boolPtrForTest(false)}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatal(err)
	}
	settings := entities.NewSettings("user")
	settings.SetAuthMode(entities.AuthModeAnthropicCompatible)
	settings.SetClaudeCodeOAuthToken("saved-oauth")
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{"user": settings}})
	req := &entities.RunServerRequest{UserID: "user", AgentType: "claude-acp", ClaudeAuthMode: "oauth"}
	if err := manager.prepareModelConnections(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	session := NewKubernetesSession("test-auth", req, "deploy", "service", "pvc", "test-ns", 9000, nil, nil)
	resolved := manager.buildSessionSettings(context.Background(), session, req, nil)
	if resolved.Env["CLAUDE_CODE_OAUTH_TOKEN"] != "saved-oauth" || resolved.Env["CLAUDE_CODE_USE_BEDROCK"] != "0" {
		t.Fatal("profile OAuth selection did not materialize saved OAuth credentials")
	}
	if settings.AuthMode() != entities.AuthModeAnthropicCompatible {
		t.Fatal("stored auth mode changed")
	}
}

func TestBuildSessionSettings_ProfileSelectsTeamSettings(t *testing.T) {
	cfg := &config.Config{KubernetesSession: config.KubernetesSessionConfig{Namespace: "test", Image: "test-image", BasePort: 9000, PVCEnabled: boolPtrForTest(false)}}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	team := entities.NewSettings("org/team")
	team.SetAuthMode(entities.AuthModeOAuth)
	team.SetClaudeCodeOAuthToken("team-oauth")
	team.SetEnvVars(map[string]string{"SHARED": "team"})
	personal := entities.NewSettings("user")
	personal.SetAuthMode(entities.AuthModeOAuth)
	personal.SetClaudeCodeOAuthToken("personal-oauth")
	personal.SetEnvVars(map[string]string{"SHARED": "personal", "PERSONAL_ONLY": "private"})
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{"org/team": team, "user": personal}})
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	pc := entities.NewSessionProfileConfig()
	pc.SetSettingsTeamID("org/team")
	profile.SetConfig(pc)
	manager.SetSessionProfileRepository(profileConnectionRepository{profile: profile})
	req := &entities.RunServerRequest{UserID: "user", Teams: []string{"org/team"}, ResolvedSessionProfileID: "profile", AgentType: "claude-acp"}
	if err := manager.prepareModelConnections(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	session := NewKubernetesSession("session", req, "deploy", "service", "pvc", "test", 9000, nil, nil)
	settings := manager.buildSessionSettings(context.Background(), session, req, nil)
	if settings.Env["CLAUDE_CODE_OAUTH_TOKEN"] != "team-oauth" || settings.Env["SHARED"] != "team" || settings.Env["PERSONAL_ONLY"] != "" {
		t.Fatal("personal settings overrode selected team")
	}
}

func credentialAllocationFixture(req *entities.RunServerRequest) context.Context {
	return auth.WithCredentialAllocation(context.Background(), &sessionallocation.AllocationRequest{Status: sessionallocation.StatusAllocating, SessionID: "test-session", Request: req})
}
