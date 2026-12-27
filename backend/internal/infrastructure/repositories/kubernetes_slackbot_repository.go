package repositories

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	repoports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// LabelSlackBot is the label key for slackbot resources
	LabelSlackBot = "agentapi.proxy/slackbot"
	// LabelSlackBotID is the label key for slackbot ID
	LabelSlackBotID = "agentapi.proxy/slackbot-id"
	// LabelSlackBotScope is the label key for slackbot scope (user or team)
	LabelSlackBotScope = "agentapi.proxy/slackbot-scope"
	// LabelSlackBotUserID is the label key for slackbot user ID
	LabelSlackBotUserID = "agentapi.proxy/slackbot-user-id"
	// LabelSlackBotTeamIDHash is the label key for hashed slackbot team ID
	LabelSlackBotTeamIDHash = "agentapi.proxy/slackbot-team-id-hash"
	// AnnotationSlackBotTeamID is the annotation key for original slackbot team ID
	AnnotationSlackBotTeamID = "agentapi.proxy/slackbot-team-id"
	// SecretKeySlackBot is the key in the Secret data for slackbot JSON
	SecretKeySlackBot = "slackbot.json"
	// SlackBotSecretPrefix is the prefix for slackbot Secret names
	SlackBotSecretPrefix = "agentapi-slackbot-"
)

// slackBotJSON is the storage representation. Older records stored unchecked
// team IDs under "teams". Only authorized_teams is used at launch.
type slackBotJSON struct {
	Revision                string                    `json:"revision,omitempty"`
	ID                      string                    `json:"id"`
	Name                    string                    `json:"name"`
	UserID                  string                    `json:"user_id"`
	Scope                   entities.ResourceScope    `json:"scope,omitempty"`
	TeamID                  string                    `json:"team_id,omitempty"`
	AuthorizedTeams         []string                  `json:"authorized_teams,omitempty"`
	Status                  entities.SlackBotStatus   `json:"status"`
	BotTokenSecretName      string                    `json:"bot_token_secret_name,omitempty"`
	BotTokenSecretKey       string                    `json:"bot_token_secret_key,omitempty"`
	AppTokenSecretKey       string                    `json:"app_token_secret_key,omitempty"`
	SettingsSecretID        string                    `json:"settings_secret_id,omitempty"`
	SettingsBotTokenKey     string                    `json:"settings_bot_token_key,omitempty"`
	SettingsAppTokenKey     string                    `json:"settings_app_token_key,omitempty"`
	AllowedEventTypes       []string                  `json:"allowed_event_types,omitempty"`
	AllowedChannelNames     []string                  `json:"allowed_channel_names,omitempty"`
	AllowedUserIDs          []string                  `json:"allowed_user_ids,omitempty"`
	SessionConfig           *webhookSessionConfigJSON `json:"session_config,omitempty"`
	MaxSessions             int                       `json:"max_sessions,omitempty"`
	NotifyOnSessionCreated  *bool                     `json:"notify_on_session_created,omitempty"`
	AllowBotMessages        *bool                     `json:"allow_bot_messages,omitempty"`
	PersonalFeaturesEnabled bool                      `json:"personal_features_enabled,omitempty"`
	CreatedAt               time.Time                 `json:"created_at"`
	UpdatedAt               time.Time                 `json:"updated_at"`
}

// KubernetesSlackBotRepository implements SlackBotRepository using Kubernetes Secrets
type KubernetesSlackBotRepository struct {
	client    kubernetes.Interface
	namespace string
	mu        sync.RWMutex
}

// NewKubernetesSlackBotRepository creates a new KubernetesSlackBotRepository
func NewKubernetesSlackBotRepository(client kubernetes.Interface, namespace string) *KubernetesSlackBotRepository {
	return &KubernetesSlackBotRepository{
		client:    client,
		namespace: namespace,
	}
}

// slackBotSecretName returns the Secret name for a given slackbot ID
func slackBotSecretName(id string) string {
	return SlackBotSecretPrefix + id
}

// Create creates a new SlackBot
func (r *KubernetesSlackBotRepository) Create(ctx context.Context, slackBot *entities.SlackBot) error {
	if !auth.SlackBotCommit[auth.SlackBotCreate](ctx, slackBot) || !auth.SlackBotFields(ctx, nil, slackBot) {
		return repoports.ErrResourceOwnershipConflict
	}
	if err := slackBot.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// Check if slackbot already exists
	secretName := slackBotSecretName(slackBot.ID())
	_, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("slackbot already exists: %s", slackBot.ID())
	}
	if !errors.IsNotFound(err) {
		return fmt.Errorf("failed to check slackbot existence: %w", err)
	}

	// Save slackbot to its own Secret
	if err := r.saveSlackBot(ctx, slackBot, nil); err != nil {
		return fmt.Errorf("failed to save slackbot: %w", err)
	}

	return nil
}

// Get retrieves a SlackBot by ID
func (r *KubernetesSlackBotRepository) Get(ctx context.Context, id string) (*entities.SlackBot, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.loadSlackBot(ctx, id)
}

// List retrieves SlackBots matching the filter
func (r *KubernetesSlackBotRepository) List(ctx context.Context, filter repoports.SlackBotFilter) ([]*entities.SlackBot, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	slackBots, err := r.loadAllSlackBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load slackbots: %w", err)
	}

	var result []*entities.SlackBot
	for _, sb := range slackBots {
		// Determine accessibility based on scope:
		// - Team-scoped bots: accessible if user is a team member OR the creator
		// - User-scoped bots: accessible if user is the owner
		accessible := false
		if sb.Scope() == entities.ScopeTeam && len(filter.TeamIDs) > 0 {
			// Check team membership first
			for _, teamID := range filter.TeamIDs {
				if sb.TeamID() == teamID {
					accessible = true
					break
				}
			}
			// Also allow if user is the creator (even without team ID match)
			if !accessible && filter.UserID != "" && sb.UserID() == filter.UserID {
				accessible = true
			}
		} else {
			// User-scoped bot or no team filter: check by user ID
			if filter.UserID == "" || sb.UserID() == filter.UserID {
				accessible = true
			}
		}
		if !accessible {
			continue
		}

		// Apply additional explicit filters
		if filter.Status != "" && sb.Status() != filter.Status {
			continue
		}
		if filter.Scope != "" && sb.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && sb.TeamID() != filter.TeamID {
			continue
		}
		result = append(result, sb)
	}

	return result, nil
}

// ListAll retrieves all SlackBots without applying access filters.
func (r *KubernetesSlackBotRepository) ListAll(ctx context.Context) ([]*entities.SlackBot, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	slackBots, err := r.loadAllSlackBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load slackbots: %w", err)
	}
	return slackBots, nil
}

// Update updates an existing SlackBot
func (r *KubernetesSlackBotRepository) Update(ctx context.Context, slackBot *entities.SlackBot) error {
	if err := slackBot.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	existing, old, err := r.current(ctx, slackBot.ID())
	if err != nil {
		return err
	}
	if !auth.SlackBotCommit[auth.SlackBotUpdate](ctx, old) || !auth.SlackBotCommit[auth.SlackBotUpdate](ctx, slackBot) || !auth.SlackBotFields(ctx, old, slackBot) || !old.CreatedAt().Equal(slackBot.CreatedAt()) {
		return repoports.ErrResourceOwnershipConflict
	}
	slackBot.SetUpdatedAt(time.Now())

	if err := r.saveSlackBot(ctx, slackBot, existing); err != nil {
		return fmt.Errorf("failed to save slackbot: %w", err)
	}

	return nil
}

func (r *KubernetesSlackBotRepository) TransferOwnership(ctx context.Context, id string, expected, target repoports.ResourceOwnership) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, slackBotSecretName(id), metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return entities.ErrSlackBotNotFound{ID: id}
		}
		return fmt.Errorf("failed to get slackbot for ownership transfer: %w", err)
	}
	var stored slackBotJSON
	if err := json.Unmarshal(secret.Data[SecretKeySlackBot], &stored); err != nil {
		return fmt.Errorf("failed to decode slackbot for ownership transfer: %w", err)
	}
	if stored.Scope == "" {
		stored.Scope = entities.ScopeUser
	}
	if stored.ID != id || !auth.SlackBotTransferCommit(ctx, r.jsonToEntity(&stored), target.Scope, target.OwnerID, target.TeamID) || stored.Scope != expected.Scope || stored.UserID != expected.OwnerID || stored.TeamID != expected.TeamID {
		return repoports.ErrResourceOwnershipConflict
	}
	stored.Scope, stored.UserID, stored.TeamID, stored.UpdatedAt = target.Scope, target.OwnerID, target.TeamID, time.Now()
	stored.AuthorizedTeams = nil
	// An owner-local secret ID cannot be rebound to the destination settings.
	if stored.SettingsSecretID != "" {
		stored.SettingsSecretID, stored.SettingsBotTokenKey, stored.SettingsAppTokenKey = "", "", ""
		stored.Status = entities.SlackBotStatusPaused
	}
	stored.Revision = uuid.NewString()
	if target.Scope != entities.ScopeTeam {
		stored.TeamID = ""
	}
	data, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	secret.Data[SecretKeySlackBot] = data
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[LabelSlackBotScope], secret.Labels[LabelSlackBotUserID] = string(stored.Scope), stored.UserID
	delete(secret.Labels, LabelSlackBotTeamIDHash)
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	delete(secret.Annotations, AnnotationSlackBotTeamID)
	if stored.TeamID != "" {
		secret.Labels[LabelSlackBotTeamIDHash] = services.HashTeamID(stored.TeamID)
		secret.Annotations[AnnotationSlackBotTeamID] = stored.TeamID
	}
	if _, err := r.client.CoreV1().Secrets(r.namespace).Update(authzscope.WithOwnershipTransfer(ctx), secret, metav1.UpdateOptions{}); err != nil {
		if errors.IsConflict(err) {
			return repoports.ErrResourceOwnershipConflict
		}
		return fmt.Errorf("failed to transfer slackbot ownership: %w", err)
	}
	return nil
}

// Delete removes a SlackBot by ID
func (r *KubernetesSlackBotRepository) Delete(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	secretName := slackBotSecretName(id)
	secret, old, err := r.current(ctx, id)
	if err != nil {
		return err
	}
	if !auth.SlackBotCommit[auth.SlackBotDelete](ctx, old) {
		return repoports.ErrResourceOwnershipConflict
	}
	err = r.client.CoreV1().Secrets(r.namespace).Delete(ctx, secretName, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &secret.ResourceVersion}})
	if err != nil {
		if errors.IsNotFound(err) {
			return entities.ErrSlackBotNotFound{ID: id}
		}
		return fmt.Errorf("failed to delete slackbot secret: %w", err)
	}

	return nil
}

// loadSlackBot loads a single slackbot from its Kubernetes Secret
func (r *KubernetesSlackBotRepository) loadSlackBot(ctx context.Context, id string) (*entities.SlackBot, error) {
	_, bot, err := r.current(ctx, id)
	return bot, err
}

func (r *KubernetesSlackBotRepository) current(ctx context.Context, id string) (*corev1.Secret, *entities.SlackBot, error) {
	secretName := slackBotSecretName(id)
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil, entities.ErrSlackBotNotFound{ID: id}
		}
		return nil, nil, fmt.Errorf("failed to get slackbot secret: %w", err)
	}

	data, ok := secret.Data[SecretKeySlackBot]
	if !ok {
		return nil, nil, fmt.Errorf("slackbot secret missing data key: %s", SecretKeySlackBot)
	}

	var sbj slackBotJSON
	if err := json.Unmarshal(data, &sbj); err != nil {
		return nil, nil, fmt.Errorf("failed to unmarshal slackbot: %w", err)
	}

	bot := r.jsonToEntity(&sbj)
	if !bot.ValidOwner() || bot.ID() != id || secret.Annotations[AnnotationSlackBotTeamID] != "" && secret.Annotations[AnnotationSlackBotTeamID] != bot.TeamID() {
		return nil, nil, repoports.ErrResourceOwnershipConflict
	}
	return secret, bot, nil
}

// loadAllSlackBots loads all slackbots from Kubernetes Secrets
func (r *KubernetesSlackBotRepository) loadAllSlackBots(ctx context.Context) ([]*entities.SlackBot, error) {
	labelSelector := fmt.Sprintf("%s=true", LabelSlackBot)
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list slackbot secrets: %w", err)
	}

	result := make([]*entities.SlackBot, 0, len(secrets.Items))
	for _, secret := range secrets.Items {
		data, ok := secret.Data[SecretKeySlackBot]
		if !ok {
			continue
		}

		var sbj slackBotJSON
		if err := json.Unmarshal(data, &sbj); err != nil {
			continue
		}

		slackBot := r.jsonToEntity(&sbj)
		if !slackBot.ValidOwner() || secret.Name != slackBotSecretName(slackBot.ID()) || secret.Annotations[AnnotationSlackBotTeamID] != "" && secret.Annotations[AnnotationSlackBotTeamID] != slackBot.TeamID() {
			continue
		}
		result = append(result, slackBot)
	}

	return result, nil
}

// saveSlackBot saves a slackbot to its own Kubernetes Secret
func (r *KubernetesSlackBotRepository) saveSlackBot(ctx context.Context, slackBot *entities.SlackBot, existing *corev1.Secret) error {
	secretName := slackBotSecretName(slackBot.ID())

	// If tokens are provided, auto-set botTokenSecretName to this bot's own secret
	if slackBot.BotToken() != "" || slackBot.AppToken() != "" {
		slackBot.SetBotTokenSecretName(secretName)
	}

	sbj := r.entityToJSON(slackBot)
	sbj.Revision = uuid.NewString()
	data, err := json.Marshal(sbj)
	if err != nil {
		return fmt.Errorf("failed to marshal slackbot: %w", err)
	}

	// Build secret data: always include slackbot.json
	// Add token keys only when provided (non-empty)
	secretData := map[string][]byte{
		SecretKeySlackBot: data,
	}
	if slackBot.BotToken() != "" {
		secretData["bot-token"] = []byte(slackBot.BotToken())
	}
	if slackBot.AppToken() != "" {
		secretData["app-token"] = []byte(slackBot.AppToken())
	}

	labels := map[string]string{
		LabelSlackBot:       "true",
		LabelSlackBotID:     slackBot.ID(),
		LabelSlackBotScope:  string(slackBot.Scope()),
		LabelSlackBotUserID: slackBot.UserID(),
	}
	annotations := make(map[string]string)
	if slackBot.TeamID() != "" {
		// Use sha256 hash for team-id label to avoid issues with "/" in team IDs
		// The original team_id is stored in annotations for restoration
		labels[LabelSlackBotTeamIDHash] = services.HashTeamID(slackBot.TeamID())
		annotations[AnnotationSlackBotTeamID] = slackBot.TeamID()
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName,
			Namespace:   r.namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Type: corev1.SecretTypeOpaque,
		Data: secretData,
	}

	if existing == nil {
		_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	} else {
		for k, v := range secret.Data {
			existing.Data[k] = v
		}
		if slackBot.BotTokenSecretName() == "" {
			delete(existing.Data, "bot-token")
			delete(existing.Data, "app-token")
		}
		existing.Labels, existing.Annotations = labels, annotations
		_, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, existing, metav1.UpdateOptions{})
	}
	if errors.IsConflict(err) || errors.IsAlreadyExists(err) {
		return repoports.ErrResourceOwnershipConflict
	}
	if err == nil {
		slackBot.SetRevision(sbj.Revision)
	}
	return err
}

// jsonToEntity converts JSON representation to entity
func (r *KubernetesSlackBotRepository) jsonToEntity(sbj *slackBotJSON) *entities.SlackBot {
	slackBot := entities.NewSlackBot(sbj.ID, sbj.Name, sbj.UserID)
	slackBot.SetScope(sbj.Scope)
	slackBot.SetTeamID(sbj.TeamID)
	if len(sbj.AuthorizedTeams) > 0 {
		slackBot.SetTeams(sbj.AuthorizedTeams)
	}
	slackBot.SetStatus(sbj.Status)
	if sbj.BotTokenSecretName != "" {
		slackBot.SetBotTokenSecretName(sbj.BotTokenSecretName)
	}
	if sbj.BotTokenSecretKey != "" {
		slackBot.SetBotTokenSecretKey(sbj.BotTokenSecretKey)
	}
	if sbj.AppTokenSecretKey != "" {
		slackBot.SetAppTokenSecretKey(sbj.AppTokenSecretKey)
	}
	if sbj.SettingsSecretID != "" {
		slackBot.SetSettingsSecret(sbj.SettingsSecretID, sbj.SettingsBotTokenKey, sbj.SettingsAppTokenKey)
	}
	if len(sbj.AllowedEventTypes) > 0 {
		slackBot.SetAllowedEventTypes(sbj.AllowedEventTypes)
	}
	if len(sbj.AllowedChannelNames) > 0 {
		slackBot.SetAllowedChannelNames(sbj.AllowedChannelNames)
	}
	if len(sbj.AllowedUserIDs) > 0 {
		slackBot.SetAllowedUserIDs(sbj.AllowedUserIDs)
	}
	if sbj.MaxSessions > 0 {
		slackBot.SetMaxSessions(sbj.MaxSessions)
	}
	if sbj.SessionConfig != nil {
		slackBot.SetSessionConfig(r.sessionConfigJSONToSlackBotEntity(sbj.SessionConfig))
	}
	slackBot.SetNotifyOnSessionCreated(sbj.NotifyOnSessionCreated)
	slackBot.SetAllowBotMessages(sbj.AllowBotMessages)
	slackBot.SetPersonalFeaturesEnabled(sbj.PersonalFeaturesEnabled)
	revision := sbj.Revision
	if revision == "" {
		revision = fmt.Sprintf("legacy:%d:%d", sbj.CreatedAt.UnixNano(), sbj.UpdatedAt.UnixNano())
	}
	slackBot.SetRevision(revision)
	slackBot.SetCreatedAt(sbj.CreatedAt)
	slackBot.SetUpdatedAt(sbj.UpdatedAt)
	return slackBot
}

// entityToJSON converts entity to JSON representation
func (r *KubernetesSlackBotRepository) entityToJSON(sb *entities.SlackBot) *slackBotJSON {
	sbj := &slackBotJSON{
		ID:                      sb.ID(),
		Name:                    sb.Name(),
		UserID:                  sb.UserID(),
		Scope:                   sb.Scope(),
		TeamID:                  sb.TeamID(),
		AuthorizedTeams:         sb.Teams(),
		Status:                  sb.Status(),
		BotTokenSecretName:      sb.BotTokenSecretName(),
		BotTokenSecretKey:       sb.BotTokenSecretKey(),
		AppTokenSecretKey:       sb.AppTokenSecretKey(),
		SettingsSecretID:        sb.SettingsSecretID(),
		SettingsBotTokenKey:     sb.SettingsBotTokenKey(),
		SettingsAppTokenKey:     sb.SettingsAppTokenKey(),
		AllowedEventTypes:       sb.AllowedEventTypes(),
		AllowedChannelNames:     sb.AllowedChannelNames(),
		AllowedUserIDs:          sb.AllowedUserIDs(),
		PersonalFeaturesEnabled: sb.PersonalFeaturesEnabled(),
		MaxSessions:             sb.MaxSessions(),
		CreatedAt:               sb.CreatedAt(),
		UpdatedAt:               sb.UpdatedAt(),
	}
	// Only store notify_on_session_created when explicitly set to false,
	// to avoid bloating stored data for the default (true) case.
	if v := sb.RawNotifyOnSessionCreated(); v != nil {
		sbj.NotifyOnSessionCreated = v
	}

	// Only store allow_bot_messages when explicitly set to true,
	// to avoid bloating stored data for the default (false) case.
	if v := sb.RawAllowBotMessages(); v != nil {
		sbj.AllowBotMessages = v
	}

	if sc := sb.SessionConfig(); sc != nil {
		sbj.SessionConfig = r.sessionConfigSlackBotEntityToJSON(sc)
	}

	return sbj
}

// sessionConfigJSONToSlackBotEntity converts session config JSON to entity
// Reuses webhookSessionConfigJSON since SlackBot uses the same WebhookSessionConfig type
func (r *KubernetesSlackBotRepository) sessionConfigJSONToSlackBotEntity(scj *webhookSessionConfigJSON) *entities.WebhookSessionConfig {
	sc := entities.NewWebhookSessionConfig()
	sc.SetEnvironment(scj.Environment)
	sc.SetTags(scj.Tags)
	sc.SetInitialMessageTemplate(scj.InitialMessageTemplate)
	sc.SetReuseMessageTemplate(scj.ReuseMessageTemplate)
	sc.SetReuseSession(scj.ReuseSession)
	sc.SetMountPayload(scj.MountPayload)
	if scj.Params != nil {
		sc.SetParams(scj.Params)
	}
	if scj.SessionProfileID != "" {
		sc.SetSessionProfileID(scj.SessionProfileID)
	}
	if scj.WorkspaceSelector != nil {
		sc.SetWorkspaceSelector(scj.WorkspaceSelector)
	}
	return sc
}

// sessionConfigSlackBotEntityToJSON converts session config entity to JSON
// Reuses webhookSessionConfigJSON since SlackBot uses the same WebhookSessionConfig type
func (r *KubernetesSlackBotRepository) sessionConfigSlackBotEntityToJSON(sc *entities.WebhookSessionConfig) *webhookSessionConfigJSON {
	scj := &webhookSessionConfigJSON{
		Environment:            sc.Environment(),
		Tags:                   sc.Tags(),
		InitialMessageTemplate: sc.InitialMessageTemplate(),
		ReuseMessageTemplate:   sc.ReuseMessageTemplate(),
		ReuseSession:           sc.ReuseSession(),
		MountPayload:           sc.MountPayload(),
		SessionProfileID:       sc.SessionProfileID(),
		WorkspaceSelector:      sc.WorkspaceSelector(),
	}
	if params := sc.Params(); params != nil {
		scj.Params = params
	}
	return scj
}
