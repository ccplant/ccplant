package repositories

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	domainservices "github.com/takutakahashi/agentapi-proxy/internal/domain/services"
	infraservices "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/slackidentity"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

const (
	// LabelSettings is the label key for settings resources
	LabelSettings = "agentapi.proxy/settings"
	// LabelSettingsName is the label key for settings name
	LabelSettingsName = "agentapi.proxy/settings-name"
	// SecretKeySettings is the key in the Secret data for settings JSON
	SecretKeySettings = "settings.json"
	// SettingsSecretPrefix is the prefix for settings Secret names
	SettingsSecretPrefix = "agentapi-settings-"
	// LabelSlackIdentity marks the deterministic Secret that owns one external
	// Slack principal. Kubernetes Create supplies the cross-replica uniqueness.
	LabelSlackIdentity = "agentapi.proxy/slack-identity"
)

const (
	slackIdentityOwnerKey      = "owner"
	slackIdentityConnectionKey = "connection_id"
	slackIdentityWorkspaceKey  = "workspace_id"
	slackIdentityMemberKey     = "member_id"
)

func slackIdentitySecretName(connectionID, workspaceID, memberID string) string {
	sum := sha256.Sum256([]byte(connectionID + "\x00" + workspaceID + "\x00" + memberID))
	return fmt.Sprintf("agentapi-slack-identity-%x", sum[:16])
}

// ClaimVerifiedSlackIdentity makes the Slack principal globally unique before
// consuming the per-user challenge. A retry by the same owner is idempotent.
func (r *KubernetesSettingsRepository) ClaimVerifiedSlackIdentity(ctx context.Context, owner, expectedChallengeHash string, identity *entities.SlackMemberIdentity, grant slackidentity.VerifiedClaim) error {
	if !grant.Matches(ctx, owner, expectedChallengeHash, identity) {
		return portrepos.ErrSlackIdentityConflict
	}
	if identity == nil || identity.Assurance != "dm_verified" || identity.ConnectionID != "managed" {
		return fmt.Errorf("invalid verified Slack identity claim")
	}
	name := slackIdentitySecretName(identity.ConnectionID, identity.WorkspaceID, identity.MemberID)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: map[string]string{LabelSlackIdentity: "true"}},
		Type:       corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			slackIdentityOwnerKey:      []byte(owner),
			slackIdentityConnectionKey: []byte(identity.ConnectionID),
			slackIdentityWorkspaceKey:  []byte(identity.WorkspaceID),
			slackIdentityMemberKey:     []byte(identity.MemberID),
		},
	}
	created, err := r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if errors.IsAlreadyExists(err) {
		return portrepos.ErrSlackIdentityConflict
	}
	if err != nil {
		return fmt.Errorf("claim Slack identity: %w", err)
	}
	if string(created.Data[slackIdentityOwnerKey]) != owner ||
		string(created.Data[slackIdentityConnectionKey]) != identity.ConnectionID ||
		string(created.Data[slackIdentityWorkspaceKey]) != identity.WorkspaceID ||
		string(created.Data[slackIdentityMemberKey]) != identity.MemberID {
		return fmt.Errorf("Slack identity is already linked to another CCPlant user")
	}
	if err := r.consumeSlackChallenge(ctx, owner, expectedChallengeHash, identity); err != nil {
		{
			uid := created.UID
			_ = r.client.CoreV1().Secrets(r.namespace).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &created.ResourceVersion}})
		}
		return err
	}
	return nil
}

func (r *KubernetesSettingsRepository) ResolveVerifiedSlackIdentity(ctx context.Context, connectionID, workspaceID, memberID string) (string, error) {
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, slackIdentitySecretName(connectionID, workspaceID, memberID), metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if string(secret.Data[slackIdentityConnectionKey]) != connectionID || string(secret.Data[slackIdentityWorkspaceKey]) != workspaceID || string(secret.Data[slackIdentityMemberKey]) != memberID {
		return "", fmt.Errorf("Slack identity binding mismatch")
	}
	owner := string(secret.Data[slackIdentityOwnerKey])
	if owner == "" {
		return "", fmt.Errorf("Slack identity binding has no owner")
	}
	return owner, nil
}

func (r *KubernetesSettingsRepository) releaseSlackIdentity(ctx context.Context, owner string, identity *entities.SlackMemberIdentity) error {
	if identity == nil || identity.ConnectionID != "managed" {
		return nil
	}
	name := slackIdentitySecretName(identity.ConnectionID, identity.WorkspaceID, identity.MemberID)
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(secret.Data[slackIdentityOwnerKey]) != owner || string(secret.Data[slackIdentityConnectionKey]) != identity.ConnectionID || string(secret.Data[slackIdentityWorkspaceKey]) != identity.WorkspaceID || string(secret.Data[slackIdentityMemberKey]) != identity.MemberID {
		return fmt.Errorf("Slack identity belongs to another CCPlant user")
	}
	uid := secret.UID
	return r.client.CoreV1().Secrets(r.namespace).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &secret.ResourceVersion}})
}

// encryptedEnvVarJSON is the JSON representation of a single encrypted env var value.
// It embeds the encryption metadata needed to select the correct decryptor.
type encryptedEnvVarJSON struct {
	EncryptedValue string    `json:"v"`
	Algorithm      string    `json:"alg"`
	KeyID          string    `json:"kid"`
	EncryptedAt    time.Time `json:"at"`
	Version        string    `json:"ver,omitempty"`
}

// Settings-managed environment variables retain their implicit scope.
// This reserved ID is excluded from the settings Secret API.
const settingsEnvironmentSecretID = "system:environment"

type secretSettingJSON struct {
	Tags            []string                       `json:"tags,omitempty"`
	ID              string                         `json:"id"`
	Name            string                         `json:"name"`
	Values          map[string]string              `json:"values,omitempty"`
	EncryptedValues map[string]encryptedEnvVarJSON `json:"encrypted_values,omitempty"`
	Projections     []entities.SecretProjection    `json:"projections,omitempty"`
	Version         int64                          `json:"version"`
	CreatedAt       time.Time                      `json:"created_at"`
	UpdatedAt       time.Time                      `json:"updated_at"`
}

// settingsJSON is the JSON representation of settings stored in Secret
type settingsJSON struct {
	SecretBindings          []entities.SecretBinding               `json:"secret_bindings,omitempty"`
	CodexConnection         *connectionJSON                        `json:"codex_connection,omitempty"`
	ClaudeConnection        *connectionJSON                        `json:"claude_connection,omitempty"`
	Name                    string                                 `json:"name"`
	Bedrock                 *bedrockJSON                           `json:"bedrock,omitempty"`
	MCPServers              map[string]*mcpServerJSON              `json:"mcp_servers,omitempty"`
	Marketplaces            map[string]*marketplaceJSON            `json:"marketplaces,omitempty"`
	ClaudeCodeOAuthToken    string                                 `json:"claude_code_oauth_token,omitempty"`
	AuthMode                string                                 `json:"auth_mode,omitempty"`
	EnabledPlugins          []string                               `json:"enabled_plugins,omitempty"`    // plugin@marketplace format
	Skills                  []string                               `json:"skills,omitempty"`             // skills.sh package sources
	EnvVars                 map[string]string                      `json:"env_vars,omitempty"`           // plain env vars (legacy / noop)
	EncryptedEnvVars        map[string]encryptedEnvVarJSON         `json:"encrypted_env_vars,omitempty"` // encrypted env vars
	PreferredTeamID         string                                 `json:"preferred_team_id,omitempty"`  // "org/team-slug" format
	GitHubAppInstallationID string                                 `json:"github_app_installation_id,omitempty"`
	GitHubRepositories      []string                               `json:"github_repositories,omitempty"`
	SlackUserID             string                                 `json:"slack_user_id,omitempty"` // Slack DM notification user ID
	SlackIdentity           *entities.SlackMemberIdentity          `json:"slack_identity,omitempty"`
	SlackChallenge          *slackIdentityChallengeJSON            `json:"slack_identity_challenge,omitempty"`
	SlackHomeChannelEnabled *bool                                  `json:"slack_home_channel_enabled,omitempty"`
	NotificationChannels    []string                               `json:"notification_channels,omitempty"`     // Active notification channels
	ExternalSessionManagers []entities.ExternalSessionManagerEntry `json:"external_session_managers,omitempty"` // Registered external session managers
	DefaultSessionProfileID string                                 `json:"default_session_profile_id,omitempty"`
	TeamProfileIDs          []string                               `json:"enabled_team_session_profile_ids,omitempty"`
	TeamProfileCredentials  map[string]string                      `json:"team_profile_credential_sources,omitempty"`
	DefaultAgentType        string                                 `json:"default_agent_type,omitempty"`
	AutoSuspend             *entities.AutoSuspendSettings          `json:"auto_suspend,omitempty"`
	PendingSecretDetaches   []string                               `json:"pending_secret_detaches,omitempty"`
	SecretSettings          []secretSettingJSON                    `json:"secret_settings,omitempty"`
	CreatedAt               time.Time                              `json:"created_at"`
	UpdatedAt               time.Time                              `json:"updated_at"`
}

type slackIdentityChallengeJSON struct {
	Lookup            string    `json:"lookup"`
	WorkspaceID       string    `json:"workspace_id"`
	Salt              string    `json:"salt"`
	Hash              string    `json:"hash"`
	ExpiresAt         time.Time `json:"expires_at"`
	AttemptsRemaining int       `json:"attempts_remaining"`
}

// bedrockJSON is the JSON representation of Bedrock settings
type bedrockJSON struct {
	Enabled         bool   `json:"enabled"`
	Model           string `json:"model,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	RoleARN         string `json:"role_arn,omitempty"`
	Profile         string `json:"profile,omitempty"`
}

// mcpServerJSON is the JSON representation of a single MCP server
type mcpServerJSON struct {
	Type    string            `json:"type"`
	URL     string            `json:"url,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// marketplaceJSON is the JSON representation of a single marketplace
type marketplaceJSON struct {
	URL string `json:"url"`
}

// KubernetesSettingsRepository implements SettingsRepository using Kubernetes Secrets
type KubernetesSettingsRepository struct {
	client             kubernetes.Interface
	namespace          string
	encryptionRegistry *infraservices.EncryptionServiceRegistry // optional; nil = store env_vars as plain text
}

// NewKubernetesSettingsRepository creates a new KubernetesSettingsRepository.
// The registry encrypts Secret values when configured.
func NewKubernetesSettingsRepository(client kubernetes.Interface, namespace string, registry ...*infraservices.EncryptionServiceRegistry) *KubernetesSettingsRepository {
	var reg *infraservices.EncryptionServiceRegistry
	if len(registry) > 0 {
		reg = registry[0]
	}
	return &KubernetesSettingsRepository{
		client:             client,
		namespace:          namespace,
		encryptionRegistry: reg,
	}
}

// Save persists settings (creates or updates)
func (r *KubernetesSettingsRepository) Save(ctx context.Context, settings *entities.Settings) error {
	return r.saveSettings(ctx, settings, nil)
}
func (r *KubernetesSettingsRepository) SaveSlackIdentity(ctx context.Context, settings *entities.Settings, mutation auth.SlackIdentityMutation) error {
	return r.saveSettings(ctx, settings, &mutation)
}
func (r *KubernetesSettingsRepository) newSettingsSecret(ctx context.Context, settings *entities.Settings, generated *[]entities.SecretSetting) (*corev1.Secret, error) {
	secretName := r.secretName(settings.Name())
	labelValue := sanitizeLabelValue(settings.Name())

	data, err := r.encodeSettings(ctx, settings, generated)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal settings: %w", err)
	}

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName,
			Annotations: settingsAnnotations(settings.Name()),
			Namespace:   r.namespace,
			Labels: map[string]string{
				LabelSettings:     "true",
				LabelSettingsName: labelValue,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeySettings: data,
		},
	}, nil
}

func (r *KubernetesSettingsRepository) saveSettings(ctx context.Context, settings *entities.Settings, mutation *auth.SlackIdentityMutation) error {
	if err := settings.Validate(); err != nil {
		return fmt.Errorf("invalid settings: %w", err)
	}

	write := auth.SettingsGranted(ctx, settings.Name(), entities.PermissionSettingsWrite, settings.SettingsRevision())
	if (!write && mutation == nil) || settingsaccess.Scope(settings.Name()) == "" {
		return portrepos.ErrSettingsConflict
	}
	var generated []entities.SecretSetting
	secret, err := r.newSettingsSecret(ctx, settings, &generated)
	if err != nil {
		return err
	}
	secretName := secret.Name
	data := secret.Data[SecretKeySettings]

	secrets := r.client.CoreV1().Secrets(r.namespace)
	existing, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		if settings.SettingsRevision() != "" {
			return portrepos.ErrSettingsConflict
		}
		if mutation != nil {
			if !write {
				var fields settingsJSON
				if err := json.Unmarshal(data, &fields); err != nil {
					return err
				}
				only := settingsJSON{Name: settings.Name(), CreatedAt: fields.CreatedAt, UpdatedAt: fields.UpdatedAt, SlackIdentity: fields.SlackIdentity, SlackChallenge: fields.SlackChallenge, SlackHomeChannelEnabled: fields.SlackHomeChannelEnabled}
				secret.Data[SecretKeySettings], err = json.Marshal(only)
				if err != nil {
					return err
				}
			}
			if !mutation.Matches(ctx, entities.NewSettings(settings.Name()), settings) {
				return portrepos.ErrSlackIdentityConflict
			}
		} else if settings.SlackIdentity() != nil || settings.SlackChallenge() != nil || settings.SlackHomeChannelEnabled() {
			return portrepos.ErrSlackIdentityConflict
		}
		created, err := secrets.Create(ctx, secret, metav1.CreateOptions{})
		if err == nil {
			settings.SetSettingsRevision(settingsRevision(created))
			if write {
				syncBindings(settings, created, generated)
			}
		}
		if errors.IsAlreadyExists(err) {
			if mutation == nil {
				return portrepos.ErrSettingsConflict
			}
			return portrepos.ErrSlackIdentityConflict
		}
		return err
	}
	if err != nil {
		return err
	}
	var current, updated settingsJSON
	if json.Unmarshal(existing.Data[SecretKeySettings], &current) != nil || json.Unmarshal(data, &updated) != nil || storedOwner(existing, current.Name) != settings.Name() {
		return portrepos.ErrSettingsSecretConflict
	}
	if settingsRevision(existing) != settings.SettingsRevision() {
		if mutation != nil {
			return portrepos.ErrSlackIdentityConflict
		}
		return portrepos.ErrSettingsConflict
	}
	if !write {
		current.SlackIdentity = updated.SlackIdentity
		current.SlackChallenge = updated.SlackChallenge
		current.SlackHomeChannelEnabled = updated.SlackHomeChannelEnabled
		updated = current
	}
	updated.Name = settings.Name()
	if write {
		// Only new records generated by bindValues belong to this write.
		updated.SecretSettings = updated.SecretSettings[len(updated.SecretSettings)-len(generated):]
		for _, stored := range current.SecretSettings {
			if stored.ID != settingsEnvironmentSecretID {
				updated.SecretSettings = append(updated.SecretSettings, stored)
			}
		}
	}
	updated.PendingSecretDetaches = current.PendingSecretDetaches
	if mutation == nil {
		updated.SlackIdentity = current.SlackIdentity
		updated.SlackChallenge = current.SlackChallenge
		updated.SlackHomeChannelEnabled = current.SlackHomeChannelEnabled
	} else {
		stored, err := r.fromSecret(ctx, existing)
		if err != nil {
			return err
		}
		if !mutation.Matches(ctx, stored, settings) {
			return portrepos.ErrSlackIdentityConflict
		}
		if mutation.CanRelease(ctx, stored) {
			if err := r.releaseSlackIdentity(ctx, stored.Name(), stored.SlackIdentity()); err != nil {
				return err
			}
		}
	}
	secret.Data[SecretKeySettings], err = json.Marshal(updated)
	if err != nil {
		return err
	}
	secret.ResourceVersion = existing.ResourceVersion
	secret.UID = existing.UID
	saved, err := secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if err == nil {
		settings.SetSettingsRevision(settingsRevision(saved))
		if write {
			syncBindings(settings, saved, generated)
		}
	}
	if errors.IsConflict(err) && mutation == nil {
		return portrepos.ErrSettingsConflict
	}
	if errors.IsConflict(err) && mutation != nil {
		return portrepos.ErrSlackIdentityConflict
	}
	return err
}

func (r *KubernetesSettingsRepository) AppendSettingsSecrets(ctx context.Context, owner string, additions []entities.SecretSetting, grants []auth.SettingsSecretGrant) error {
	if len(grants) != len(additions) {
		return portrepos.ErrSettingsSecretConflict
	}
	for i, item := range additions {
		if !grants[i].Matches(ctx, owner, item.ID, entities.PermissionSettingsSecretCreate) {
			return portrepos.ErrSettingsSecretConflict
		}
	}
	return r.appendSettingsSecrets(ctx, owner, additions)
}

func (r *KubernetesSettingsRepository) appendSettingsSecrets(ctx context.Context, owner string, additions []entities.SecretSetting) error {

	name := r.secretName(owner)
	return r.modifySettingsSecrets(ctx, owner, name, func(settings *entities.Settings) (bool, error) {
		all := settings.SecretSettings()
		byID := make(map[string]int, len(all))
		for index, secret := range all {
			byID[secret.ID] = index
		}
		changed := false
		for _, secret := range additions {
			if secret.ID == settingsEnvironmentSecretID || slices.Contains(settings.PendingSecretDetaches(), secret.ID) {
				return false, portrepos.ErrSettingsSecretConflict
			}
			if index, ok := byID[secret.ID]; ok {
				existing := &all[index]
				if existing.Version != 1 || !maps.Equal(existing.Values, secret.Values) {
					return false, fmt.Errorf("previously migrated settings secret was changed")
				}
				if existing.Name != secret.Name {
					existing.Name = secret.Name
					existing.UpdatedAt = secret.UpdatedAt
					changed = true
				}
				continue
			}
			byID[secret.ID] = len(all)
			all = append(all, secret)
			changed = true
		}
		if !changed {
			return false, nil
		}
		settings.SetSecretSettings(all)
		return true, nil
	})
}

func (r *KubernetesSettingsRepository) CommitSettingsSecret(ctx context.Context, owner string, next entities.SecretSetting, mutation auth.SettingsSecretMutation) error {
	err := r.modifySettingsSecrets(ctx, owner, r.secretName(owner), func(settings *entities.Settings) (bool, error) {
		before := settings.SecretSettings()
		if !mutation.Apply(ctx, settings, next) || settings.ResolveBindings() != nil {
			return false, portrepos.ErrSettingsSecretConflict
		}
		for _, old := range before {
			if old.ID != next.ID {
				continue
			}
			for key := range old.Values {
				ref := entities.SecretKeyRef{SecretID: old.ID, Key: key}
				if _, ok := settings.SecretValue(ref); !ok && r.usedOutsideSettings(ctx, owner, ref) {
					return false, portrepos.ErrSettingsSecretConflict
				}
			}
		}
		return true, nil
	})
	if errors.IsConflict(err) || errors.IsAlreadyExists(err) {
		return portrepos.ErrSettingsSecretConflict
	}
	return err
}

func (r *KubernetesSettingsRepository) modifySettingsSecrets(ctx context.Context, owner, name string, apply func(*entities.Settings) (bool, error)) error {
	secrets := r.client.CoreV1().Secrets(r.namespace)
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return errors.IsConflict(err) || errors.IsAlreadyExists(err)
	}, func() error {
		stored, err := secrets.Get(ctx, name, metav1.GetOptions{})
		create := errors.IsNotFound(err)
		var settings *entities.Settings
		switch {
		case create:
			settings = entities.NewSettings(owner)
			stored = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: map[string]string{
					LabelSettings: "true", LabelSettingsName: sanitizeLabelValue(owner),
				}},
				Type: corev1.SecretTypeOpaque,
			}
		case err != nil:
			return err
		default:
			settings, err = r.fromSecret(ctx, stored)
			if err != nil {
				return err
			}
		}
		if settings.Name() != owner {
			return portrepos.ErrSettingsSecretConflict
		}
		changed, err := apply(settings)
		if err != nil || !changed {
			return err
		}
		data, err := r.toJSON(ctx, settings)
		if err != nil {
			return err
		}
		if stored.Data == nil {
			stored.Data = make(map[string][]byte)
		}
		stored.Annotations = settingsAnnotations(owner)
		stored.Data[SecretKeySettings] = data
		if create {
			_, err = secrets.Create(ctx, stored, metav1.CreateOptions{})
		} else {
			_, err = secrets.Update(ctx, stored, metav1.UpdateOptions{})
		}
		return err
	})
}

// FindByName retrieves settings by name
func (r *KubernetesSettingsRepository) FindByName(ctx context.Context, name string) (*entities.Settings, error) {
	if !auth.SettingsLookupAllowed(ctx, name) && (settingsaccess.List(ctx) || !settingsaccess.Allows(ctx, name)) {
		return nil, portrepos.ErrSettingsNotFound
	}

	secretName := r.secretName(name)

	if name == "base" && settingsaccess.Allows(ctx, name) {
		ctx = authzscope.WithBaseSettingsRead(ctx, r.namespace, secretName)
	}
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", portrepos.ErrSettingsNotFound, name)
		}
		return nil, fmt.Errorf("failed to get settings secret: %w", err)
	}

	var doc settingsJSON
	if json.Unmarshal(secret.Data[SecretKeySettings], &doc) != nil || storedOwner(secret, doc.Name) != name {
		return nil, portrepos.ErrSettingsNotFound
	}
	settings, err := r.fromSecret(ctx, secret)
	if err != nil {
		return nil, err
	}

	if settings.Name() != name {
		return nil, portrepos.ErrSettingsNotFound
	}

	return settings, nil
}

func (r *KubernetesSettingsRepository) RejectSlackChallenge(ctx context.Context, name, hash string) error {
	return r.consumeSlackChallenge(ctx, name, hash, nil)
}
func (r *KubernetesSettingsRepository) consumeSlackChallenge(ctx context.Context, name, expectedHash string, identity *entities.SlackMemberIdentity) error {
	var next *entities.SlackIdentityChallenge
	for attempt := 0; attempt < 4; attempt++ {
		secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, r.secretName(name), metav1.GetOptions{})
		if err != nil {
			return err
		}
		settings, err := r.fromSecret(ctx, secret)
		if err != nil {
			return err
		}
		current := settings.SlackChallenge()
		if settings.Name() != name || current == nil || current.Hash != expectedHash || current.AttemptsRemaining <= 0 || !time.Now().Before(current.ExpiresAt) || settings.SlackIdentity() != nil || (identity != nil && (identity.ConnectionID != "managed" || identity.Assurance != "dm_verified" || identity.WorkspaceID != current.WorkspaceID || identity.MemberID == "")) {
			return fmt.Errorf("slack challenge compare failed")
		}
		if identity == nil {
			current.AttemptsRemaining--
			next = current
			if current.AttemptsRemaining == 0 {
				next = nil
			}
		}
		settings.SetSlackChallenge(next)
		if identity != nil {
			settings.SetSlackIdentity(identity)
		}
		data, err := r.toJSON(ctx, settings)
		if err != nil {
			return err
		}
		updated := secret.DeepCopy()
		if updated.Data == nil {
			updated.Data = make(map[string][]byte)
		}
		updated.Data[SecretKeySettings] = data
		if _, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, updated, metav1.UpdateOptions{}); err == nil {
			return nil
		}
		if !errors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("slack challenge update conflicted repeatedly")
}

func (r *KubernetesSettingsRepository) CompleteSecretDetach(ctx context.Context, owner, id string, grant auth.ProfileSecretDetachGrant) error {
	return r.modifySettingsSecrets(ctx, owner, r.secretName(owner), func(settings *entities.Settings) (bool, error) {
		if !grant.Matches(ctx, owner, id) {
			return false, portrepos.ErrSettingsSecretConflict
		}
		pending := settings.PendingSecretDetaches()
		i := slices.Index(pending, id)
		if i < 0 {
			return false, nil
		}
		settings.SetPendingSecretDetaches(slices.Delete(pending, i, i+1))
		return true, nil
	})
}

// Delete removes settings by name
func (r *KubernetesSettingsRepository) Delete(ctx context.Context, name string) error {
	if !auth.SettingsLookupAllowed(ctx, name) {
		return portrepos.ErrSettingsNotFound
	}

	secretName := r.secretName(name)

	secrets := r.client.CoreV1().Secrets(r.namespace)
	stored, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		var current settingsJSON
		if json.Unmarshal(stored.Data[SecretKeySettings], &current) != nil || storedOwner(stored, current.Name) != name || slices.ContainsFunc(current.SecretSettings, func(item secretSettingJSON) bool {
			return item.ID != settingsEnvironmentSecretID
		}) || len(current.PendingSecretDetaches) > 0 {
			return portrepos.ErrSettingsSecretConflict
		}
		if !auth.SettingsGranted(ctx, name, entities.PermissionSettingsDelete, settingsRevision(stored)) {
			return portrepos.ErrSettingsConflict
		}
		if current.SlackIdentity != nil || current.SlackChallenge != nil {
			return portrepos.ErrSlackIdentityConflict
		}
		err = secrets.Delete(ctx, secretName, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &stored.UID, ResourceVersion: &stored.ResourceVersion}})
	}
	if err != nil {
		if errors.IsNotFound(err) {
			return fmt.Errorf("settings not found: %s", name)
		}
		return fmt.Errorf("failed to delete settings secret: %w", err)
	}

	return nil
}

// Exists checks if settings exist for the given name
func (r *KubernetesSettingsRepository) Exists(ctx context.Context, name string) (bool, error) {
	if !auth.SettingsLookupAllowed(ctx, name) && (settingsaccess.List(ctx) || !settingsaccess.Allows(ctx, name)) {
		return false, portrepos.ErrSettingsNotFound
	}

	secretName := r.secretName(name)

	stored, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check settings existence: %w", err)
	}

	var doc settingsJSON
	if json.Unmarshal(stored.Data[SecretKeySettings], &doc) != nil || storedOwner(stored, doc.Name) != name {
		return false, portrepos.ErrSettingsConflict
	}
	return true, nil
}

// List retrieves all settings
func (r *KubernetesSettingsRepository) List(ctx context.Context) ([]*entities.Settings, error) {
	if !settingsaccess.List(ctx) {
		return nil, portrepos.ErrSettingsNotFound
	}

	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=true", LabelSettings),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list settings secrets: %w", err)
	}

	var settingsList []*entities.Settings
	for _, secret := range secrets.Items {
		var doc settingsJSON
		if json.Unmarshal(secret.Data[SecretKeySettings], &doc) != nil || !settingsaccess.Allows(ctx, storedOwner(&secret, doc.Name)) {
			continue
		}
		settings, err := r.fromSecret(ctx, &secret)
		if err != nil {
			// Skip invalid settings
			continue
		}
		settingsList = append(settingsList, settingsaccess.ProjectIndex(ctx, settings))
	}

	return settingsList, nil
}

// secretName returns the Secret name for the given settings name
func (r *KubernetesSettingsRepository) secretName(name string) string {
	return SettingsSecretPrefix + sanitizeSecretName(name)
}

// encryptionSvc returns the primary encryption service, or nil if no registry is configured.
func (r *KubernetesSettingsRepository) encryptionSvc() domainservices.EncryptionService {
	if r.encryptionRegistry == nil {
		return nil
	}
	return r.encryptionRegistry.GetForEncryption()
}

// decryptionSvc returns the appropriate decryption service for the given metadata, or nil if no registry is configured.
func (r *KubernetesSettingsRepository) decryptionSvc(metadata domainservices.EncryptionMetadata) domainservices.EncryptionService {
	if r.encryptionRegistry == nil {
		return nil
	}
	return r.encryptionRegistry.GetForDecryption(metadata)
}

// toJSON converts Settings entity to JSON bytes, encrypting env_vars when a non-noop
// EncryptionServiceRegistry is configured.
func (r *KubernetesSettingsRepository) toJSON(ctx context.Context, settings *entities.Settings) ([]byte, error) {
	return r.encodeSettings(ctx, settings, nil)
}
func (r *KubernetesSettingsRepository) encodeSettings(ctx context.Context, settings *entities.Settings, generated *[]entities.SecretSetting) ([]byte, error) {
	sj := &settingsJSON{
		Name:                 settings.Name(),
		ClaudeCodeOAuthToken: settings.ClaudeCodeOAuthToken(),
		AuthMode:             string(settings.AuthMode()),
		CreatedAt:            settings.CreatedAt(),
		UpdatedAt:            settings.UpdatedAt(),
	}

	if v := settings.CodexConnection(); v != nil {
		sj.CodexConnection = &connectionJSON{Connection: v}
	}
	if v := settings.ClaudeConnection(); v != nil {
		sj.ClaudeConnection = &connectionJSON{Connection: v}
	}
	if bedrock := settings.Bedrock(); bedrock != nil {
		sj.Bedrock = &bedrockJSON{
			Enabled:         bedrock.Enabled(),
			Model:           bedrock.Model(),
			AccessKeyID:     bedrock.AccessKeyID(),
			SecretAccessKey: bedrock.SecretAccessKey(),
			RoleARN:         bedrock.RoleARN(),
			Profile:         bedrock.Profile(),
		}
	}

	if mcpServers := settings.MCPServers(); mcpServers != nil && !mcpServers.IsEmpty() {
		sj.MCPServers = make(map[string]*mcpServerJSON)
		for name, server := range mcpServers.Servers() {
			sj.MCPServers[name] = &mcpServerJSON{
				Type:    server.Type(),
				URL:     server.URL(),
				Command: server.Command(),
				Args:    server.Args(),
				Env:     server.Env(),
				Headers: server.Headers(),
			}
		}
	}

	if marketplaces := settings.Marketplaces(); marketplaces != nil && !marketplaces.IsEmpty() {
		sj.Marketplaces = make(map[string]*marketplaceJSON)
		for name, marketplace := range marketplaces.Marketplaces() {
			sj.Marketplaces[name] = &marketplaceJSON{
				URL: marketplace.URL(),
			}
		}
	}

	if plugins := settings.EnabledPlugins(); len(plugins) > 0 {
		sj.EnabledPlugins = plugins
	}
	if skills := settings.Skills(); len(skills) > 0 {
		sj.Skills = skills
	}

	if preferredTeamID := settings.PreferredTeamID(); preferredTeamID != "" {
		sj.PreferredTeamID = preferredTeamID
	}
	if installationID := settings.GitHubAppInstallationID(); installationID != "" {
		sj.GitHubAppInstallationID = installationID
	}
	sj.GitHubRepositories = settings.GitHubRepositories()

	if slackUserID := settings.SlackUserID(); slackUserID != "" {
		sj.SlackUserID = slackUserID
	}
	sj.SlackIdentity = settings.SlackIdentity()
	enabled := settings.SlackHomeChannelEnabled()
	sj.SlackHomeChannelEnabled = &enabled
	if challenge := settings.SlackChallenge(); challenge != nil {
		sj.SlackChallenge = &slackIdentityChallengeJSON{Lookup: challenge.Lookup, WorkspaceID: challenge.WorkspaceID, Salt: challenge.Salt, Hash: challenge.Hash, ExpiresAt: challenge.ExpiresAt, AttemptsRemaining: challenge.AttemptsRemaining}
	}

	if channels := settings.NotificationChannels(); len(channels) > 0 {
		sj.NotificationChannels = channels
	}

	if managers := settings.ExternalSessionManagers(); len(managers) > 0 {
		sj.ExternalSessionManagers = managers
	}

	if id := settings.DefaultSessionProfileID(); id != "" {
		sj.DefaultSessionProfileID = id
	}
	sj.TeamProfileIDs = settings.EnabledTeamSessionProfileIDs()
	sj.TeamProfileCredentials = settings.TeamProfileCredentialSources()
	if agentType := settings.DefaultAgentType(); agentType != "" {
		sj.DefaultAgentType = agentType
	}
	sj.AutoSuspend = settings.AutoSuspend()
	sj.PendingSecretDetaches = settings.PendingSecretDetaches()
	secrets := settings.SecretSettings()
	additions := sj.bindValues(settings)
	if generated != nil {
		*generated = additions
	}
	secrets = append(secrets, additions...)
	for _, secretSetting := range secrets {
		stored := secretSettingJSON{
			ID: secretSetting.ID, Name: secretSetting.Name, Tags: secretSetting.Tags,
			Projections: secretSetting.Projections, Version: secretSetting.Version,
			CreatedAt: secretSetting.CreatedAt, UpdatedAt: secretSetting.UpdatedAt,
		}
		if enc := r.encryptionSvc(); enc != nil && enc.Algorithm() != "noop" {
			stored.EncryptedValues = make(map[string]encryptedEnvVarJSON, len(secretSetting.Values))
			for key, value := range secretSetting.Values {
				encrypted, err := enc.Encrypt(ctx, value)
				if err != nil {
					return nil, fmt.Errorf("failed to encrypt secret setting %q key %q: %w", secretSetting.ID, key, err)
				}
				stored.EncryptedValues[key] = encryptedEnvVarJSON{
					EncryptedValue: encrypted.EncryptedValue, Algorithm: encrypted.Metadata.Algorithm,
					KeyID: encrypted.Metadata.KeyID, EncryptedAt: encrypted.Metadata.EncryptedAt,
					Version: encrypted.Metadata.Version,
				}
			}
		} else {
			stored.Values = secretSetting.Values
		}
		sj.SecretSettings = append(sj.SecretSettings, stored)
	}

	return json.Marshal(sj)
}

// fromSecret converts a Kubernetes Secret to Settings entity, decrypting env_vars as needed.
func (r *KubernetesSettingsRepository) fromSecret(ctx context.Context, secret *corev1.Secret) (*entities.Settings, error) {
	data, ok := secret.Data[SecretKeySettings]
	if !ok {
		return nil, fmt.Errorf("secret missing settings data")
	}

	var sj settingsJSON
	if err := json.Unmarshal(data, &sj); err != nil {
		return nil, fmt.Errorf("failed to unmarshal settings: %w", err)
	}

	// Use the name from JSON; fall back to the Secret label if it is empty
	// (which can happen with settings stored before the name field was populated).
	settingsName := storedOwner(secret, sj.Name)
	if settingsName == "" {
		return nil, portrepos.ErrSettingsNotFound
	}
	settings := entities.NewSettings(settingsName)
	settings.SetSettingsRevision(settingsRevision(secret))
	settings.SetCreatedAt(sj.CreatedAt)
	settings.SetUpdatedAt(sj.UpdatedAt)
	settings.SetPendingSecretDetaches(sj.PendingSecretDetaches)
	if len(sj.SecretSettings) > 0 {
		secretSettings := make([]entities.SecretSetting, 0, len(sj.SecretSettings))
		for _, stored := range sj.SecretSettings {
			if stored.ID == settingsEnvironmentSecretID {
				sj.EnvVars = stored.Values
				sj.EncryptedEnvVars = stored.EncryptedValues
				continue
			}
			values, err := r.decodeSettingsSecretValues(ctx, stored)
			if err != nil {
				return nil, err
			}
			secretSettings = append(secretSettings, entities.SecretSetting{
				ID: stored.ID, Name: stored.Name, Tags: stored.Tags, Values: values, Projections: stored.Projections,
				Version: stored.Version, CreatedAt: stored.CreatedAt, UpdatedAt: stored.UpdatedAt,
			})
		}
		settings.SetSecretSettings(secretSettings)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.Bedrock != nil {
		bedrock := entities.NewBedrockSettings(sj.Bedrock.Enabled)
		bedrock.SetModel(sj.Bedrock.Model)
		bedrock.SetAccessKeyID(sj.Bedrock.AccessKeyID)
		bedrock.SetSecretAccessKey(sj.Bedrock.SecretAccessKey)
		bedrock.SetRoleARN(sj.Bedrock.RoleARN)
		bedrock.SetProfile(sj.Bedrock.Profile)
		settings.SetBedrock(bedrock)
		// Reset updatedAt since SetBedrock updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if len(sj.MCPServers) > 0 {
		mcpServers := entities.NewMCPServersSettings()
		for name, serverJSON := range sj.MCPServers {
			server := entities.NewMCPServer(name, serverJSON.Type)
			server.SetURL(serverJSON.URL)
			server.SetCommand(serverJSON.Command)
			server.SetArgs(serverJSON.Args)
			server.SetEnv(serverJSON.Env)
			server.SetHeaders(serverJSON.Headers)

			mcpServers.SetServer(name, server)
		}
		settings.SetMCPServers(mcpServers)
		// Reset updatedAt since SetMCPServers updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if len(sj.Marketplaces) > 0 {
		marketplaces := entities.NewMarketplacesSettings()
		for name, mpJSON := range sj.Marketplaces {
			marketplace := entities.NewMarketplace(name)
			marketplace.SetURL(mpJSON.URL)
			marketplaces.SetMarketplace(name, marketplace)
		}
		settings.SetMarketplaces(marketplaces)
		// Reset updatedAt since SetMarketplaces updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if len(sj.EnabledPlugins) > 0 {
		settings.SetEnabledPlugins(sj.EnabledPlugins)
		// Reset updatedAt since SetEnabledPlugins updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	if len(sj.Skills) > 0 {
		settings.SetSkills(sj.Skills)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.ClaudeCodeOAuthToken != "" {
		settings.SetClaudeCodeOAuthToken(sj.ClaudeCodeOAuthToken)
		// Reset updatedAt since SetClaudeCodeOAuthToken updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.AuthMode != "" {
		settings.SetAuthMode(entities.AuthMode(sj.AuthMode))
		// Reset updatedAt since SetAuthMode updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	codexConnection, connectionErr := r.decodeConnection(ctx, sj.CodexConnection)
	if connectionErr != nil {
		return nil, connectionErr
	}
	claudeConnection, connectionErr := r.decodeConnection(ctx, sj.ClaudeConnection)
	if connectionErr != nil {
		return nil, connectionErr
	}
	settings.SetCodexConnection(codexConnection)
	settings.SetClaudeConnection(claudeConnection)
	settings.SetUpdatedAt(sj.UpdatedAt)
	// The same decoder handles legacy fields and the settings-managed Secret.
	env, err := r.decodeSettingsSecretValues(ctx, secretSettingJSON{
		ID: settingsEnvironmentSecretID, Values: sj.EnvVars, EncryptedValues: sj.EncryptedEnvVars,
	})
	if err != nil {
		return nil, err
	}
	if len(env) > 0 {
		settings.SetEnvVars(env)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.PreferredTeamID != "" {
		settings.SetPreferredTeamID(sj.PreferredTeamID)
		// Reset updatedAt since SetPreferredTeamID updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	if sj.GitHubAppInstallationID != "" {
		settings.SetGitHubAppInstallationID(sj.GitHubAppInstallationID)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.SlackUserID != "" {
		settings.SetSlackUserID(sj.SlackUserID)
		// Reset updatedAt since SetSlackUserID updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	if sj.SlackIdentity != nil {
		settings.SetSlackIdentity(sj.SlackIdentity)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	if sj.SlackHomeChannelEnabled != nil {
		settings.SetSlackHomeChannelEnabled(*sj.SlackHomeChannelEnabled)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	if challenge := sj.SlackChallenge; challenge != nil {
		settings.SetSlackChallenge(&entities.SlackIdentityChallenge{Lookup: challenge.Lookup, WorkspaceID: challenge.WorkspaceID, Salt: challenge.Salt, Hash: challenge.Hash, ExpiresAt: challenge.ExpiresAt, AttemptsRemaining: challenge.AttemptsRemaining})
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if len(sj.NotificationChannels) > 0 {
		settings.SetNotificationChannels(sj.NotificationChannels)
		// Reset updatedAt since SetNotificationChannels updates it
		settings.SetUpdatedAt(sj.UpdatedAt)
	}
	settings.SetGitHubRepositories(sj.GitHubRepositories)
	settings.SetUpdatedAt(sj.UpdatedAt)

	if len(sj.ExternalSessionManagers) > 0 {
		settings.SetExternalSessionManagers(sj.ExternalSessionManagers)
		settings.SetUpdatedAt(sj.UpdatedAt)
	}

	if sj.DefaultSessionProfileID != "" {
		settings.SetDefaultSessionProfileID(sj.DefaultSessionProfileID)
	}
	settings.SetEnabledTeamSessionProfileIDs(sj.TeamProfileIDs)
	settings.SetTeamProfileCredentialSources(sj.TeamProfileCredentials)
	if sj.DefaultAgentType != "" {
		settings.SetDefaultAgentType(sj.DefaultAgentType)
	}
	if sj.AutoSuspend != nil {
		settings.SetAutoSuspend(sj.AutoSuspend)
	}
	settings.SecretBindings = sj.SecretBindings
	if err := settings.ResolveBindings(); err != nil {
		return nil, err
	}
	// Hydration must not invalidate an existing Slack posting grant.
	settings.SetUpdatedAt(sj.UpdatedAt)

	return settings, nil
}

func (r *KubernetesSettingsRepository) decodeSettingsSecretValues(ctx context.Context, stored secretSettingJSON) (map[string]string, error) {
	values := make(map[string]string, len(stored.Values)+len(stored.EncryptedValues))
	maps.Copy(values, stored.Values)
	for key, encrypted := range stored.EncryptedValues {
		metadata := domainservices.EncryptionMetadata{
			Algorithm: encrypted.Algorithm, KeyID: encrypted.KeyID,
			EncryptedAt: encrypted.EncryptedAt, Version: encrypted.Version,
		}
		service := r.decryptionSvc(metadata)
		if service == nil {
			return nil, fmt.Errorf("no decryption service for secret setting %q", stored.ID)
		}
		value, err := service.Decrypt(ctx, &domainservices.EncryptedData{
			EncryptedValue: encrypted.EncryptedValue,
			Metadata:       metadata,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt secret setting %q", stored.ID)
		}
		values[key] = value
	}
	return values, nil
}

func sanitizeSecretName(s string) string {
	// Convert to lowercase
	sanitized := strings.ToLower(s)
	// Replace non-alphanumeric characters (except dash) with dash
	re := regexp.MustCompile(`[^a-z0-9-]`)
	sanitized = re.ReplaceAllString(sanitized, "-")
	// Remove leading/trailing dashes
	sanitized = strings.Trim(sanitized, "-")
	// Collapse multiple dashes
	re = regexp.MustCompile(`-+`)
	sanitized = re.ReplaceAllString(sanitized, "-")
	// Truncate to 253 characters (max Secret name length is 253)
	if len(sanitized) > 253-len(SettingsSecretPrefix) {
		sanitized = sanitized[:253-len(SettingsSecretPrefix)]
	}
	return sanitized
}

// sanitizeLabelValue sanitizes a string to be used as a Kubernetes label value
func sanitizeLabelValue(s string) string {
	// Label values must be 63 characters or less
	// Must start and end with alphanumeric character (or be empty)
	// Can contain dashes, underscores, dots, and alphanumerics
	re := regexp.MustCompile(`[^a-zA-Z0-9_.-]`)
	sanitized := re.ReplaceAllString(s, "-")
	// Remove leading/trailing invalid chars
	sanitized = strings.Trim(sanitized, "-_.")
	// Truncate to 63 characters
	if len(sanitized) > 63 {
		sanitized = sanitized[:63]
	}
	// Ensure it ends with alphanumeric
	sanitized = strings.TrimRight(sanitized, "-_.")
	return sanitized
}

// ListSettingsSecretMetadata deliberately skips fromSecret and its decryption
// of credentials. Never return the stored plaintext or encrypted values.
func (r *KubernetesSettingsRepository) ListSettingsSecretMetadata(ctx context.Context, owner string, grant auth.SettingsSecretListGrant) ([]entities.SecretSetting, error) {
	if !grant.Matches(ctx, owner) {
		return nil, portrepos.ErrSettingsNotFound
	}
	stored, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, r.secretName(owner), metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil, portrepos.ErrSettingsNotFound
	}
	if err != nil {
		return nil, err
	}
	var doc settingsJSON
	if err := json.Unmarshal(stored.Data[SecretKeySettings], &doc); err != nil {
		return nil, err
	}
	doc.Name = storedOwner(stored, doc.Name)
	if doc.Name == "" || !grant.Matches(ctx, doc.Name) {
		return nil, portrepos.ErrSettingsNotFound
	}
	result := make([]entities.SecretSetting, 0, len(doc.SecretSettings))
	for _, item := range doc.SecretSettings {
		if item.ID == settingsEnvironmentSecretID {
			continue
		}
		keys := make(map[string]string, len(item.Values)+len(item.EncryptedValues))
		for key := range item.Values {
			keys[key] = ""
		}
		for key := range item.EncryptedValues {
			keys[key] = ""
		}
		result = append(result, entities.SecretSetting{ID: item.ID, Name: item.Name, Tags: item.Tags, Values: keys, Projections: item.Projections, Version: item.Version, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt})
	}
	return result, nil
}

func storedOwner(s *corev1.Secret, name string) string {
	label := s.Labels[LabelSettingsName]
	owner := settingsaccess.StoredName(name, label, s.Annotations)
	if owner == "" || s.Name != SettingsSecretPrefix+sanitizeSecretName(owner) || label != "" && label != sanitizeLabelValue(owner) {
		return ""
	}
	return owner
}
func settingsAnnotations(owner string) map[string]string {
	return map[string]string{settingsaccess.ScopeAnnotation: settingsaccess.Scope(owner), "agentapi.proxy/settings-generation": rand.Text()}
}
func settingsRevision(s *corev1.Secret) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(s.UID)+"/"+s.ResourceVersion+"/"+s.Annotations["agentapi.proxy/settings-generation"]+"/"+string(s.Data[SecretKeySettings]))))
}

// ComposeSettingsSecrets copies opaque stored fields in one resource-version
// guarded update. Do not call fromSecret or toJSON here: both resolve values.
func (r *KubernetesSettingsRepository) ComposeSettingsSecrets(ctx context.Context, owner string, batch []portrepos.SecretComposition) error {
	conflict := portrepos.ErrSettingsSecretConflict
	if len(batch) == 0 {
		return conflict
	}
	for _, out := range batch {
		if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, out.Metadata.ID, entities.PermissionSettingsSecretCreate); !ok || out.Metadata.ID == settingsEnvironmentSecretID {
			return conflict
		}
		for _, src := range out.Sources {
			if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, src.SecretID, entities.PermissionSettingsSecretUse); !ok || src.SecretID == settingsEnvironmentSecretID {
				return conflict
			}
		}
	}
	secrets := r.client.CoreV1().Secrets(r.namespace)
	stored, err := secrets.Get(ctx, r.secretName(owner), metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return conflict
	}
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	var name string
	var entries []json.RawMessage
	if json.Unmarshal(stored.Data[SecretKeySettings], &doc) != nil || json.Unmarshal(doc["name"], &name) != nil || storedOwner(stored, name) != owner || json.Unmarshal(doc["secret_settings"], &entries) != nil {
		return conflict
	}
	type sourceEntry struct {
		ID        string                     `json:"id"`
		Version   int64                      `json:"version"`
		Values    map[string]json.RawMessage `json:"values"`
		Encrypted map[string]json.RawMessage `json:"encrypted_values"`
	}
	sources := map[string]sourceEntry{}
	for _, raw := range entries {
		var item sourceEntry
		if json.Unmarshal(raw, &item) != nil || item.ID == "" || sources[item.ID].ID != "" {
			return conflict
		}
		sources[item.ID] = item
	}
	seen := map[string]bool{}
	remaining := corev1.MaxSecretSize
	for _, out := range batch {
		m := out.Metadata
		if seen[m.ID] || sources[m.ID].ID != "" || len(out.Sources) == 0 {
			return conflict
		}
		seen[m.ID] = true
		next := struct {
			secretSettingJSON
			Plain  map[string]json.RawMessage `json:"values,omitempty"`
			Sealed map[string]json.RawMessage `json:"encrypted_values,omitempty"`
		}{secretSettingJSON: secretSettingJSON{ID: m.ID, Name: m.Name, Tags: m.Tags, Projections: m.Projections, Version: 1, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}, Plain: map[string]json.RawMessage{}, Sealed: map[string]json.RawMessage{}}
		for key, src := range out.Sources {
			item, ok := sources[src.SecretID]
			if !ok || item.Version != src.Version {
				return conflict
			}
			encrypted, hasEncrypted := item.Encrypted[src.Key]
			plain, hasPlain := item.Values[src.Key]
			if hasEncrypted == hasPlain {
				return conflict
			}
			remaining -= len(encrypted) + len(plain) + len(key)
			if remaining < 0 {
				return conflict
			}
			if hasEncrypted {
				next.Sealed[key] = encrypted
			} else {
				// Do not propagate legacy plaintext when encryption is enabled.
				if enc := r.encryptionSvc(); enc != nil && enc.Algorithm() != "noop" {
					return conflict
				}
				next.Plain[key] = plain
			}
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		entries = append(entries, raw)
	}
	doc["secret_settings"], err = json.Marshal(entries)
	if err != nil {
		return err
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	stored.Data[SecretKeySettings] = data
	total := 0
	for _, v := range stored.Data {
		total += len(v)
	}
	if total > corev1.MaxSecretSize {
		return conflict
	}
	_, err = secrets.Update(ctx, stored, metav1.UpdateOptions{})
	if errors.IsConflict(err) {
		return conflict
	}
	return err
}
