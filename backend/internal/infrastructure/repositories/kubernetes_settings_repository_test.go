package repositories

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubernetesSettingsRepository_Save(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")

	settings := entities.NewSettings("test-user")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("anthropic.claude-sonnet-4-20250514-v1:0")
	bedrock.SetAccessKeyID("AKIAIOSFODNN7EXAMPLE")
	settings.SetBedrock(bedrock)

	ctx := context.Background()
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save settings: %v", err)
	}

	// Verify Secret was created
	secret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-test-user", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get secret: %v", err)
	}

	if secret.Labels[LabelSettings] != "true" {
		t.Errorf("Expected label %s to be 'true'", LabelSettings)
	}
	if _, ok := secret.Data[SecretKeySettings]; !ok {
		t.Error("Expected settings.json key in secret data")
	}
}

func TestKubernetesSettingsRepository_Save_VerifySecretContent(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")

	settings := entities.NewSettings("verify-content")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("anthropic.claude-sonnet-4-20250514-v1:0")
	bedrock.SetAccessKeyID("AKIAIOSFODNN7EXAMPLE")
	bedrock.SetSecretAccessKey("wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")
	bedrock.SetRoleARN("arn:aws:iam::123456789012:role/ExampleRole")
	bedrock.SetProfile("production")
	settings.SetBedrock(bedrock)

	ctx := context.Background()
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save settings: %v", err)
	}

	// Verify Secret was created in Kubernetes
	secret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-verify-content", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get secret from Kubernetes: %v", err)
	}

	// Verify Secret labels
	if secret.Labels[LabelSettings] != "true" {
		t.Errorf("Expected label %s to be 'true', got '%s'", LabelSettings, secret.Labels[LabelSettings])
	}
	if secret.Labels[LabelSettingsName] != "verify-content" {
		t.Errorf("Expected label %s to be 'verify-content', got '%s'", LabelSettingsName, secret.Labels[LabelSettingsName])
	}

	// Verify Secret type
	if secret.Type != corev1.SecretTypeOpaque {
		t.Errorf("Expected Secret type to be Opaque, got '%s'", secret.Type)
	}

	// Verify Secret data contains settings.json
	data, ok := secret.Data[SecretKeySettings]
	if !ok {
		t.Fatal("Expected settings.json key in secret data")
	}

	// Parse and verify JSON content
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("Failed to parse secret data as JSON: %v", err)
	}

	// Verify name
	if parsed["name"] != "verify-content" {
		t.Errorf("Expected name 'verify-content' in JSON, got '%v'", parsed["name"])
	}

	// Verify bedrock section exists
	bedrockData, ok := parsed["bedrock"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected bedrock section in JSON")
	}

	// Verify all bedrock fields
	if bedrockData["enabled"] != true {
		t.Errorf("Expected enabled=true, got %v", bedrockData["enabled"])
	}
	if bedrockData["model"] != "anthropic.claude-sonnet-4-20250514-v1:0" {
		t.Errorf("Expected model='anthropic.claude-sonnet-4-20250514-v1:0', got '%v'", bedrockData["model"])
	}
	require.NotContains(t, bedrockData, "access_key_id")
	require.NotContains(t, bedrockData, "secret_access_key")
	require.NotEmpty(t, parsed["secret_bindings"])
	if bedrockData["role_arn"] != "arn:aws:iam::123456789012:role/ExampleRole" {
		t.Errorf("Expected role_arn to be preserved, got '%v'", bedrockData["role_arn"])
	}
	if bedrockData["profile"] != "production" {
		t.Errorf("Expected profile='production', got '%v'", bedrockData["profile"])
	}

	// Verify timestamps exist
	if parsed["created_at"] == nil {
		t.Error("Expected created_at in JSON")
	}
	if parsed["updated_at"] == nil {
		t.Error("Expected updated_at in JSON")
	}
}

func TestKubernetesSettingsRepository_SaveUpdate(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Create initial settings
	settings := entities.NewSettings("test-user")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("model-v1")
	settings.SetBedrock(bedrock)
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save initial settings: %v", err)
	}

	// Update settings
	updatedBedrock := entities.NewBedrockSettings(true)
	updatedBedrock.SetModel("model-v2")
	settings.SetBedrock(updatedBedrock)
	err = repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to update settings: %v", err)
	}

	// Verify updated
	loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "test-user"), "test-user")
	if err != nil {
		t.Fatalf("Failed to load settings: %v", err)
	}
	if loaded.Bedrock().Model() != "model-v2" {
		t.Errorf("Expected model 'model-v2', got '%s'", loaded.Bedrock().Model())
	}
}

func TestKubernetesSettingsRepository_SaveUpdateWithLibSQL(t *testing.T) {
	ctx := context.Background()
	store, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "settings.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := NewKubernetesSettingsRepository(client, "default")
	settings := entities.NewSettings("libsql-user")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("model-v1")
	settings.SetBedrock(bedrock)
	if err := repo.Save(settingsWriteRequest(t, settings), settings); err != nil {
		t.Fatalf("save initial settings: %v", err)
	}

	bedrock.SetModel("model-v2")
	if err := repo.Save(settingsWriteRequest(t, settings), settings); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "libsql-user"), "libsql-user")
	if err != nil {
		t.Fatalf("load updated settings: %v", err)
	}
	if got := loaded.Bedrock().Model(); got != "model-v2" {
		t.Fatalf("model = %q, want model-v2", got)
	}
}

func TestKubernetesSettingsRepository_SaveUpdate_AllFields(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Create initial settings with all fields
	settings := entities.NewSettings("update-all-fields")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("anthropic.claude-sonnet-4-20250514-v1:0")
	bedrock.SetAccessKeyID("AKIAIOSFODNN7INITIAL")
	bedrock.SetSecretAccessKey("initial-secret-key")
	bedrock.SetRoleARN("arn:aws:iam::111111111111:role/InitialRole")
	bedrock.SetProfile("initial-profile")
	settings.SetBedrock(bedrock)

	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save initial settings: %v", err)
	}

	// Verify initial save in Kubernetes Secret
	secret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-update-all-fields", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get initial secret: %v", err)
	}
	if secret.Labels[LabelSettings] != "true" {
		t.Error("Expected settings label on initial secret")
	}

	// Update all fields
	updatedBedrock := entities.NewBedrockSettings(true)
	updatedBedrock.SetModel("anthropic.claude-opus-4-20250514-v1:0")
	updatedBedrock.SetAccessKeyID("AKIAIOSFODNN7UPDATED")
	updatedBedrock.SetSecretAccessKey("updated-secret-key")
	updatedBedrock.SetRoleARN("arn:aws:iam::222222222222:role/UpdatedRole")
	updatedBedrock.SetProfile("updated-profile")
	settings.SetBedrock(updatedBedrock)
	settings.SetGitHubAppInstallationID("4242")
	settings.SetGitHubRepositories([]string{"acme/payments", "acme/shared"})

	err = repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to update settings: %v", err)
	}

	// Verify Secret was updated in Kubernetes (not recreated)
	updatedSecret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-update-all-fields", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get updated secret: %v", err)
	}

	// Parse and verify updated content
	data, ok := updatedSecret.Data[SecretKeySettings]
	if !ok {
		t.Fatal("Expected settings.json key in updated secret")
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("Failed to parse updated secret data: %v", err)
	}

	bedrockData, ok := parsed["bedrock"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected bedrock section in updated JSON")
	}

	// Verify all updated values
	if bedrockData["model"] != "anthropic.claude-opus-4-20250514-v1:0" {
		t.Errorf("Expected updated model 'anthropic.claude-opus-4-20250514-v1:0', got '%v'", bedrockData["model"])
	}
	require.NotContains(t, bedrockData, "access_key_id")
	require.NotContains(t, bedrockData, "secret_access_key")
	require.NotEmpty(t, parsed["secret_bindings"])
	if bedrockData["role_arn"] != "arn:aws:iam::222222222222:role/UpdatedRole" {
		t.Errorf("Expected updated role_arn, got '%v'", bedrockData["role_arn"])
	}
	if bedrockData["profile"] != "updated-profile" {
		t.Errorf("Expected updated profile 'updated-profile', got '%v'", bedrockData["profile"])
	}
	if parsed["github_app_installation_id"] != "4242" {
		t.Errorf("Expected github_app_installation_id='4242', got '%v'", parsed["github_app_installation_id"])
	}
	if repositories, ok := parsed["github_repositories"].([]interface{}); !ok || len(repositories) != 2 {
		t.Errorf("Expected two github_repositories, got '%v'", parsed["github_repositories"])
	}

	// Verify through FindByName as well
	loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "update-all-fields"), "update-all-fields")
	if err != nil {
		t.Fatalf("Failed to load settings after update: %v", err)
	}

	if loaded.Bedrock().Model() != "anthropic.claude-opus-4-20250514-v1:0" {
		t.Errorf("FindByName: Expected model 'anthropic.claude-opus-4-20250514-v1:0', got '%s'", loaded.Bedrock().Model())
	}
	if loaded.Bedrock().AccessKeyID() != "AKIAIOSFODNN7UPDATED" {
		t.Errorf("FindByName: Expected access_key_id 'AKIAIOSFODNN7UPDATED', got '%s'", loaded.Bedrock().AccessKeyID())
	}
	if loaded.Bedrock().SecretAccessKey() != "updated-secret-key" {
		t.Errorf("FindByName: Expected secret_access_key 'updated-secret-key', got '%s'", loaded.Bedrock().SecretAccessKey())
	}
	if loaded.Bedrock().RoleARN() != "arn:aws:iam::222222222222:role/UpdatedRole" {
		t.Errorf("FindByName: Expected role_arn to be updated, got '%s'", loaded.Bedrock().RoleARN())
	}
	if loaded.Bedrock().Profile() != "updated-profile" {
		t.Errorf("FindByName: Expected profile 'updated-profile', got '%s'", loaded.Bedrock().Profile())
	}
	if loaded.GitHubAppInstallationID() != "4242" {
		t.Errorf("FindByName: Expected github_app_installation_id '4242', got '%s'", loaded.GitHubAppInstallationID())
	}
	if got := loaded.GitHubRepositories(); len(got) != 2 || got[0] != "acme/payments" || got[1] != "acme/shared" {
		t.Errorf("FindByName: unexpected github_repositories: %v", got)
	}
}

func TestKubernetesSettingsRepository_SaveUpdate_VerifySecretOverwritten(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Create initial settings
	settings := entities.NewSettings("overwrite-test")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetModel("model-v1")
	settings.SetBedrock(bedrock)
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save initial settings: %v", err)
	}

	// Get initial Secret version
	initialSecret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-overwrite-test", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get initial secret: %v", err)
	}
	initialData := string(initialSecret.Data[SecretKeySettings])

	// Update settings
	updatedBedrock := entities.NewBedrockSettings(true)
	updatedBedrock.SetModel("model-v2")
	settings.SetBedrock(updatedBedrock)
	err = repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to update settings: %v", err)
	}

	// Verify Secret was updated (not recreated with different name)
	updatedSecret, err := client.CoreV1().Secrets("default").Get(ctx, "agentapi-settings-overwrite-test", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Failed to get updated secret: %v", err)
	}
	updatedData := string(updatedSecret.Data[SecretKeySettings])

	// Data should be different
	if initialData == updatedData {
		t.Error("Expected Secret data to be different after update")
	}

	// Parse updated data and verify model
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(updatedData), &parsed); err != nil {
		t.Fatalf("Failed to parse updated data: %v", err)
	}
	bedrockData := parsed["bedrock"].(map[string]interface{})
	if bedrockData["model"] != "model-v2" {
		t.Errorf("Expected updated model 'model-v2', got '%v'", bedrockData["model"])
	}

	// Verify only one Secret exists with this prefix
	secrets, err := client.CoreV1().Secrets("default").List(ctx, metav1.ListOptions{
		LabelSelector: LabelSettings + "=true",
	})
	if err != nil {
		t.Fatalf("Failed to list secrets: %v", err)
	}

	overwriteSecretCount := 0
	for _, s := range secrets.Items {
		if s.Name == "agentapi-settings-overwrite-test" {
			overwriteSecretCount++
		}
	}
	if overwriteSecretCount != 1 {
		t.Errorf("Expected exactly 1 Secret for overwrite-test, got %d", overwriteSecretCount)
	}
}

func TestKubernetesSettingsRepository_FindByName(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Save settings
	settings := entities.NewSettings("find-test")
	bedrock := entities.NewBedrockSettings(true)
	bedrock.SetSecretAccessKey("test-secret")
	settings.SetBedrock(bedrock)
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save settings: %v", err)
	}

	// Find settings
	loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "find-test"), "find-test")
	if err != nil {
		t.Fatalf("Failed to find settings: %v", err)
	}

	if loaded.Name() != "find-test" {
		t.Errorf("Expected name 'find-test', got '%s'", loaded.Name())
	}
	if loaded.Bedrock() == nil {
		t.Fatal("Expected Bedrock settings to be set")
	}
	if loaded.Bedrock().SecretAccessKey() != "test-secret" {
		t.Errorf("Expected secret access key to be preserved")
	}
}

func TestKubernetesSettingsRepository_FindByName_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	_, err := repo.FindByName(settingsaccess.Launch(ctx, "nonexistent"), "nonexistent")
	if err == nil {
		t.Error("Expected error for nonexistent settings")
	}
}

func TestKubernetesSettingsRepository_Delete(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Save settings
	settings := entities.NewSettings("delete-test")
	settings.SetBedrock(entities.NewBedrockSettings(true))
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save settings: %v", err)
	}

	// Verify exists
	exists, err := repo.Exists(settingsaccess.Launch(ctx, "delete-test"), "delete-test")
	if err != nil {
		t.Fatalf("Failed to check existence: %v", err)
	}
	if !exists {
		t.Error("Expected settings to exist")
	}

	// Delete
	err = repo.Delete(settingsDeleteRequest(t, settings), "delete-test")
	if err != nil {
		t.Fatalf("Failed to delete settings: %v", err)
	}

	// Verify deleted
	exists, err = repo.Exists(settingsaccess.Launch(ctx, "delete-test"), "delete-test")
	if err != nil {
		t.Fatalf("Failed to check existence after delete: %v", err)
	}
	if exists {
		t.Error("Expected settings to be deleted")
	}
}

func TestKubernetesSettingsRepository_Delete_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	err := repo.Delete(ctx, "nonexistent")
	if err == nil {
		t.Error("Expected error when deleting nonexistent settings")
	}
}

func TestKubernetesSettingsRepository_List(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Save multiple settings
	for _, name := range []string{"user1", "user2", "team-a"} {
		settings := entities.NewSettings(name)
		settings.SetBedrock(entities.NewBedrockSettings(true))
		err := repo.Save(settingsWriteRequest(t, settings), settings)
		if err != nil {
			t.Fatalf("Failed to save settings for %s: %v", name, err)
		}
	}

	// List all
	settingsList, err := repo.List(settingsaccess.ManagerIndex(ctx))
	if err != nil {
		t.Fatalf("Failed to list settings: %v", err)
	}

	if len(settingsList) != 3 {
		t.Errorf("Expected 3 settings, got %d", len(settingsList))
	}
}

func TestKubernetesSettingsRepository_List_SkipsInvalid(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSettingsRepository(client, "default")
	ctx := context.Background()

	// Create a valid settings secret
	settings := entities.NewSettings("valid")
	settings.SetBedrock(entities.NewBedrockSettings(true))
	err := repo.Save(settingsWriteRequest(t, settings), settings)
	if err != nil {
		t.Fatalf("Failed to save settings: %v", err)
	}

	// Create an invalid secret with the settings label but invalid data
	invalidSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agentapi-settings-invalid",
			Namespace: "default",
			Labels: map[string]string{
				LabelSettings: "true",
			},
		},
		Data: map[string][]byte{
			SecretKeySettings: []byte("invalid json"),
		},
	}
	_, err = client.CoreV1().Secrets("default").Create(ctx, invalidSecret, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create invalid secret: %v", err)
	}

	// List should only return valid settings
	settingsList, err := repo.List(settingsaccess.ManagerIndex(ctx))
	if err != nil {
		t.Fatalf("Failed to list settings: %v", err)
	}

	if len(settingsList) != 1 {
		t.Errorf("Expected 1 valid settings, got %d", len(settingsList))
	}
}

func TestSanitizeSecretName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"simple", "simple"},
		{"UPPERCASE", "uppercase"},
		{"with spaces", "with-spaces"},
		{"org/team-slug", "org-team-slug"},
		{"user@example.com", "user-example-com"},
		{"--leading-trailing--", "leading-trailing"},
		{"multiple---dashes", "multiple-dashes"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := sanitizeSecretName(tt.input)
			if result != tt.expected {
				t.Errorf("sanitizeSecretName(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestKubernetesSettingsRepositoryAutoSuspendRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	settings := entities.NewSettings("user-1")
	settings.SetAutoSuspend(&entities.AutoSuspendSettings{Enabled: true, IdleTimeoutMinutes: 240})
	if err := repo.Save(settingsWriteRequest(t, settings), settings); err != nil {
		t.Fatal(err)
	}
	loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "user-1"), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoSuspend() == nil || !loaded.AutoSuspend().Enabled || loaded.AutoSuspend().IdleTimeoutMinutes != 240 {
		t.Fatalf("auto suspend policy was not preserved: %#v", loaded.AutoSuspend())
	}
}

func TestKubernetesSettingsRepositoryEnabledTeamProfilesRoundTrip(t *testing.T) {
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	settings := entities.NewSettings("alice")
	settings.SetEnabledTeamSessionProfileIDs([]string{"profile-a", "profile-b"})
	settings.SetTeamProfileCredentialSources(map[string]string{"profile-a": "session_user", "profile-b": "none"})

	require.NoError(t, repo.Save(settingsWriteRequest(t, settings), settings))
	loaded, err := repo.FindByName(settingsaccess.Launch(context.Background(), "alice"), "alice")
	require.NoError(t, err)
	require.Equal(t, []string{"profile-a", "profile-b"}, loaded.EnabledTeamSessionProfileIDs())
	require.Equal(t, map[string]string{"profile-a": "session_user", "profile-b": "none"}, loaded.TeamProfileCredentialSources())
}

func TestSanitizeLabelValue(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"simple", "simple"},
		{"with spaces", "with-spaces"},
		{"org/team-slug", "org-team-slug"},
		{"--leading-trailing--", "leading-trailing"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := sanitizeLabelValue(tt.input)
			if result != tt.expected {
				t.Errorf("sanitizeLabelValue(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestAppendSettingsSecretsKeepsExistingValuesOnRetry(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	initial := entities.SecretSetting{ID: "existing", Name: "Existing", Values: map[string]string{"token": "initial"}, Version: 1}
	migrated := entities.SecretSetting{ID: "migrated", Name: "Migrated", Values: map[string]string{"api_key": "fixture"}, Version: 1}

	require.NoError(t, repo.appendSettingsSecrets(ctx, "owner", []entities.SecretSetting{initial}))
	require.NoError(t, repo.appendSettingsSecrets(ctx, "owner", []entities.SecretSetting{migrated}))
	migrated.Name = "Migrated gateway"
	require.NoError(t, repo.appendSettingsSecrets(ctx, "owner", []entities.SecretSetting{migrated}))

	settings, err := repo.FindByName(settingsaccess.Launch(ctx, "owner"), "owner")
	require.NoError(t, err)
	require.Len(t, settings.SecretSettings(), 2)
	require.Equal(t, initial.Values, settings.SecretSettings()[0].Values)
	require.Equal(t, migrated.Values, settings.SecretSettings()[1].Values)
	require.Equal(t, migrated.Name, settings.SecretSettings()[1].Name)

	migrated.Values = map[string]string{"api_key": "replacement"}
	require.Error(t, repo.appendSettingsSecrets(ctx, "owner", []entities.SecretSetting{migrated}))
	settings, err = repo.FindByName(settingsaccess.Launch(ctx, "owner"), "owner")
	require.NoError(t, err)
	require.Equal(t, "fixture", settings.SecretSettings()[1].Values["api_key"])
}

func TestSettingsSecretSurvivesStaleSettingsSave(t *testing.T) {
	ctx := context.Background()
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	stale := entities.NewSettings("alice")
	require.NoError(t, repo.Save(settingsWriteRequest(t, stale), stale))
	item := entities.SecretSetting{ID: "s", Name: "one", Version: 1, Values: map[string]string{"key": "fixture"}}
	require.NoError(t, repo.appendSettingsSecrets(ctx, "alice", []entities.SecretSetting{item}))
	require.Error(t, repo.Save(settingsWriteRequest(t, stale), stale))
	require.Error(t, repo.Delete(ctx, "alice"))
	stored, err := repo.FindByName(settingsaccess.Launch(ctx, "alice"), "alice")
	require.NoError(t, err)
	require.Len(t, stored.SecretSettings(), 1)
	require.Equal(t, item.Values, stored.SecretSettings()[0].Values)
	require.Error(t, repo.AppendSettingsSecrets(ctx, "alice", []entities.SecretSetting{item}, nil))
}

func TestSettingsGrantAtStorage(t *testing.T) {
	ctx := t.Context()
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "test")
	first := entities.NewSettings("alice")
	require.Error(t, repo.Save(ctx, first))
	require.NoError(t, repo.Save(settingsWriteRequest(t, first), first))
	_, err := repo.FindByName(ctx, "alice")
	require.Error(t, err)
	_, err = repo.List(ctx)
	require.Error(t, err)
	_, err = repo.FindByName(settingsaccess.Launch(ctx, "bob"), "alice")
	require.Error(t, err)
	read := settingsaccess.Launch(ctx, "alice")
	require.Error(t, repo.Delete(read, "alice"))
	require.Error(t, repo.Save(read, first))
	old := *first
	del := settingsDeleteRequest(t, &old)
	write := settingsWriteRequest(t, &old)
	require.NoError(t, repo.Save(settingsWriteRequest(t, first), first))
	require.Error(t, repo.Save(write, &old))
	require.Error(t, repo.Delete(del, "alice"))
	require.NoError(t, repo.Delete(settingsDeleteRequest(t, first), "alice"))
	next := entities.NewSettings("alice")
	require.NoError(t, repo.Save(settingsWriteRequest(t, next), next))
	require.Error(t, repo.Save(write, &old))
	require.Error(t, repo.Delete(del, "alice"))
	_, err = repo.FindByName(read, "alice")
	require.NoError(t, err)
}

func TestSettingsLegacyResolution(t *testing.T) {
	for _, tc := range []struct {
		label, name, owner, scope string
		ok                        bool
	}{
		{"alice", "", "alice", "", true}, {"base", "", "base", "", true}, {"", "", "base", "", false},
		{"org-dev", "org/dev", "org/dev", "team", true}, {"org-dev", "org/dev", "org-dev", "", false},
		{"org-dev", "", "org/dev", "", false}, {"bob", "alice", "alice", "", false},
		{"alice", "alice", "alice", "system", false}, {"base", "base", "base", "unknown", false},
		{"base", "base", "BASE", "", false},
	} {
		t.Run(tc.owner+"-"+tc.scope, func(t *testing.T) {
			annotations := map[string]string{}
			if tc.scope != "" {
				annotations[settingsaccess.ScopeAnnotation] = tc.scope
			}
			data, err := json.Marshal(settingsJSON{Name: tc.name})
			require.NoError(t, err)
			s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SettingsSecretPrefix + sanitizeSecretName(tc.owner), Namespace: "test", Labels: map[string]string{LabelSettingsName: tc.label, LabelSettings: "true"}, Annotations: annotations}, Data: map[string][]byte{SecretKeySettings: data}}
			repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(s), "test")
			ctx := settingsaccess.Launch(t.Context(), tc.owner)
			if tc.owner == "base" {
				ctx = settingsaccess.Base(t.Context())
			}
			got, err := repo.FindByName(ctx, tc.owner)
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, tc.owner, got.Name())
			} else {
				require.Error(t, err)
			}
			exists, err := repo.Exists(ctx, tc.owner)
			require.Equal(t, tc.ok, exists)
			require.Equal(t, tc.ok, err == nil)
		})
	}
}

func TestSlackPostingSettingsVersionSurvivesDefaultAgentRead(t *testing.T) {
	r := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "test")
	s := entities.NewSettings("owner")
	s.SetDefaultAgentType("pi")
	require.NoError(t, r.Save(settingsWriteRequest(t, s), s))
	ctx := settingsaccess.Slack(t.Context(), s.Name())
	for range 2 {
		got, err := r.FindByName(ctx, s.Name())
		require.NoError(t, err)
		require.Equal(t, s.UpdatedAt().UnixNano(), got.UpdatedAt().UnixNano())
	}
}

func TestSettingsEnvironmentMigratesOnSave(t *testing.T) {
	ctx := t.Context()
	const owner = "alice"
	values := map[string]string{"APP_TOKEN": "fixture", "SECOND_TOKEN": "encrypted fixture"}
	t.Setenv("CCPLANT_TEST_SETTINGS_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	encryption, err := services.NewLocalEncryptionService("", "CCPLANT_TEST_SETTINGS_ENCRYPTION_KEY")
	require.NoError(t, err)
	encrypted, err := encryption.Encrypt(ctx, values["SECOND_TOKEN"])
	require.NoError(t, err)
	legacy, err := json.Marshal(settingsJSON{
		Name:    owner,
		EnvVars: map[string]string{"APP_TOKEN": values["APP_TOKEN"], "SECOND_TOKEN": "legacy fallback"},
		EncryptedEnvVars: map[string]encryptedEnvVarJSON{
			"SECOND_TOKEN": {
				EncryptedValue: encrypted.EncryptedValue, Algorithm: encrypted.Metadata.Algorithm,
				KeyID: encrypted.Metadata.KeyID, EncryptedAt: encrypted.Metadata.EncryptedAt,
				Version: encrypted.Metadata.Version,
			},
		},
		SecretSettings: []secretSettingJSON{{ID: "sec_existing", Name: "Existing", Version: 1}},
	})
	require.NoError(t, err)
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: SettingsSecretPrefix + owner,
			Annotations: settingsAnnotations(owner),
		},
		Data: map[string][]byte{SecretKeySettings: legacy},
	})
	repo := NewKubernetesSettingsRepository(client, "default", services.NewEncryptionServiceRegistry(encryption))
	stored, err := repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	require.Equal(t, values, stored.EnvVars())
	require.NoError(t, repo.Save(settingsWriteRequest(t, stored), stored))

	raw, err := client.CoreV1().Secrets("default").Get(ctx, SettingsSecretPrefix+owner, metav1.GetOptions{})
	require.NoError(t, err)
	var doc settingsJSON
	require.NoError(t, json.Unmarshal(raw.Data[SecretKeySettings], &doc))
	require.Empty(t, doc.EnvVars)
	require.Empty(t, doc.EncryptedEnvVars)
	require.Len(t, doc.SecretBindings, 2)
	require.Len(t, doc.SecretSettings, 3)
	for _, secret := range doc.SecretSettings {
		if secret.ID != "sec_existing" {
			require.Empty(t, secret.Values)
			require.Len(t, secret.EncryptedValues, 1)
		}
	}
	stored, err = repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	require.Equal(t, values, stored.EnvVars())
	require.Len(t, stored.SecretSettings(), 3)
	require.ElementsMatch(t, doc.SecretBindings, stored.SecretBindings)
	require.NoError(t, repo.Save(settingsWriteRequest(t, stored), stored))
	stored, err = repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	require.ElementsMatch(t, doc.SecretBindings, stored.SecretBindings)
	require.Len(t, stored.SecretSettings(), 3)

	stored.SetEnvVars(nil)
	require.NoError(t, repo.Save(settingsWriteRequest(t, stored), stored))
	stored, err = repo.FindByName(settingsaccess.Launch(ctx, owner), owner)
	require.NoError(t, err)
	require.Empty(t, stored.EnvVars())
	require.Empty(t, stored.SecretBindings)
	require.Len(t, stored.SecretSettings(), 3)
}

func TestSecretBindingMigrationAndRotation(t *testing.T) {
	ctx := slackRequest(t, "alice")
	repo := NewKubernetesSettingsRepository(fake.NewSimpleClientset(), "default")
	initial := entities.NewSettings("alice")
	servers := entities.NewMCPServersSettings()
	server := entities.NewMCPServer("service", "stdio")
	server.SetCommand("service")
	server.SetEnv(map[string]string{"TOKEN": "fixture"})
	server.SetHeaders(map[string]string{"Authorization": "header"})
	servers.SetServer("service", server)
	initial.SetMCPServers(servers)
	initial.SetClaudeCodeOAuthToken("oauth")
	require.NoError(t, repo.Save(settingsWriteRequest(t, initial), initial))
	read := func() *entities.Settings {
		loaded, err := repo.FindByName(settingsaccess.Launch(ctx, "alice"), "alice")
		require.NoError(t, err)
		return loaded
	}
	stored := read()
	require.Len(t, stored.SecretBindings, 3)
	require.Equal(t, "oauth", stored.ClaudeCodeOAuthToken())
	require.Equal(t, "header", stored.MCPServers().GetServer("service").Headers()["Authorization"])
	var ref entities.SecretKeyRef
	for _, b := range stored.SecretBindings {
		if b.Kind == "mcp_env" {
			ref = b.SecretKeyRef
		}
	}
	require.NotEmpty(t, ref.SecretID)
	binding := entities.SecretBinding{SecretTarget: entities.SecretTarget{Kind: "env", Name: "SECOND"}, SecretKeyRef: ref}
	require.NoError(t, stored.ApplyBinding(binding))
	stored.SecretBindings = append(stored.SecretBindings, binding)
	require.NoError(t, repo.Save(settingsWriteRequest(t, stored), stored))
	stored = read()
	require.Len(t, stored.SecretSettings(), 3)
	grant, ok := auth.AuthorizeSettingsSecret(ctx, "alice", ref.SecretID, entities.PermissionSettingsSecretValues)
	require.True(t, ok)
	for _, old := range stored.SecretSettings() {
		if old.ID != ref.SecretID {
			continue
		}
		next := old
		next.Version++
		next.Values = map[string]string{"other": "sibling"}
		require.Error(t, repo.CommitSettingsSecret(ctx, "alice", next, grant.Observe(old)))
		next.Values[ref.Key] = "rotated"
		require.NoError(t, repo.CommitSettingsSecret(ctx, "alice", next, grant.Observe(old)))
	}
	stored = read()
	require.Equal(t, map[string]string{"SECOND": "rotated"}, stored.EnvVars())
	require.Equal(t, map[string]string{"TOKEN": "rotated"}, stored.MCPServers().GetServer("service").Env())
	require.Error(t, entities.NewSettings("bob").ApplyBinding(binding))
	require.Error(t, stored.ApplyBinding(entities.SecretBinding{SecretTarget: binding.SecretTarget, SecretKeyRef: entities.SecretKeyRef{SecretID: ref.SecretID, Key: "missing"}}))
}

func TestUserFileSecretMigration(t *testing.T) {
	ctx := sandboxTestRequest(t)
	client := fake.NewSimpleClientset()
	repo := NewKubernetesUserFileRepository(client, "default")
	original := entities.NewUserFile("file", "credential", "/home/agentapi/key", "fixture", "0600")
	record := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: repo.secretName("alice"), Namespace: "default", Labels: map[string]string{LabelUserFiles: "true"}, Annotations: map[string]string{userFileOwner: "alice"}}, Data: userFilesToSecretData([]*entities.UserFile{original})}
	_, err := client.CoreV1().Secrets("default").Create(ctx, record, metav1.CreateOptions{})
	require.NoError(t, err)
	edit, ok := auth.AuthorizeUserFile[auth.UserFileUpdate](ctx, "alice", "file")
	require.True(t, ok)
	metadata, revision, err := repo.Update(ctx, "alice", "file", userFileRevision(record), edit, entities.UserFilePatch{})
	require.NoError(t, err)
	require.NotNil(t, metadata.Source)
	require.Empty(t, metadata.Content())
	require.True(t, repo.settings.usedOutsideSettings(ctx, "alice", *metadata.Source))
	raw, err := repo.load(ctx, "alice")
	require.NoError(t, err)
	require.NotContains(t, raw.Data, "0.content")
	next, _, err := repo.Update(ctx, "alice", "file", revision, edit, entities.UserFilePatch{})
	require.NoError(t, err)
	require.Equal(t, metadata.Source, next.Source)
	use, ok := auth.AuthorizeUserFileUse(ctx, "session", &entities.RunServerRequest{UserID: "alice"})
	require.True(t, ok)
	files, err := repo.ForSession(ctx, "session", "alice", use)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "fixture", files[0].Content())
	_, err = repo.ForSession(ctx, "session", "bob", use)
	require.Error(t, err)
}

func TestProfileSecretBindingsRoundTrip(t *testing.T) {
	ctx := slackRequest(t, "alice")
	repo := NewKubernetesSessionProfileRepository(fake.NewSimpleClientset(), "default")
	s := entities.NewSettings("alice")
	s.SetSecretSettings([]entities.SecretSetting{{ID: "sec_profile", Name: "profile", Version: 1, Values: map[string]string{"selected": "fixture-value", "hidden": "other-value"}}})
	require.NoError(t, repo.connections.Save(settingsWriteRequest(t, s), s))
	cfg := entities.NewSessionProfileConfig()
	cfg.SetProfileFiles([]entities.ProfileFile{{Path: "/home/agentapi/credential", Permissions: "0400"}})
	mcp := entities.NewMCPServersSettings()
	server := entities.NewMCPServer("example", "stdio")
	server.SetCommand("example")
	mcp.SetServer("example", server)
	cfg.SetMCPServers(mcp)
	ref := entities.SecretKeyRef{SecretID: "sec_profile", Key: "selected"}
	for _, target := range []entities.SecretTarget{{Kind: "file", Name: "/home/agentapi/credential"}, {Kind: "mcp_env", Server: "example", Name: "API_TOKEN"}, {Kind: "env", Name: "TOKEN"}} {
		cfg.SecretBindings = append(cfg.SecretBindings, entities.SecretBinding{SecretTarget: target, SecretKeyRef: ref})
	}
	require.NoError(t, cfg.ResolveProfileBindings(s))
	profile := entities.NewSessionProfile("bound", "Bound", "alice")
	profile.SetConfig(cfg)
	require.NoError(t, repo.create(ctx, profile, nil))
	stored, err := repo.client.CoreV1().Secrets("default").Get(ctx, sessionProfileSecretName(profile.ID()), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotContains(t, string(stored.Data[SecretKeySessionProfile]), "fixture-value")
	require.True(t, repo.connections.usedOutsideSettings(ctx, "alice", ref))
	loaded, err := repo.Get(ctx, profile.ID())
	require.NoError(t, err)
	got := loaded.Config()
	require.Empty(t, got.SecretIDs())
	require.Equal(t, map[string]string{"TOKEN": "fixture-value"}, got.Environment())
	require.Equal(t, "fixture-value", got.ProfileFiles()[0].Content)
	require.Equal(t, map[string]string{"API_TOKEN": "fixture-value"}, got.MCPServers().GetServer("example").Env())
}
