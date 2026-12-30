package webhook

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/core/configrender"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	sessionuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/session"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// WebhookSessionService encapsulates common logic shared between
// GitHub and Custom webhook controllers: session creation, session reuse,
// template rendering, trigger sorting, session limits, and delivery recording.
type WebhookSessionService struct {
	refs           *schedule.KubernetesManager
	repo           repositories.WebhookRepository
	sessionManager repositories.SessionManager
	launcher       *sessionuc.LaunchUseCase
	githubUsers    GitHubApplicationUserResolver
}

// GitHubApplicationUserResolver maps GitHub's immutable numeric user ID to the
// application user ID that owns personal resources such as Codex auth.json.
type GitHubApplicationUserResolver interface {
	ResolveApplicationUserIDForGitHubUser(context.Context, int64, string) (string, error)
}

// NewWebhookSessionService creates a new WebhookSessionService.
func NewWebhookSessionService(repo repositories.WebhookRepository, sessionManager repositories.SessionManager, sessionProfileRepo repositories.SessionProfileRepository) *WebhookSessionService {
	return &WebhookSessionService{
		repo:           repo,
		sessionManager: sessionManager,
		launcher:       sessionuc.NewLaunchUseCase(sessionManager).WithSessionProfileRepository(sessionProfileRepo),
	}
}

// WithSettingsRepository enables personal team-profile opt-in resolution.
func (s *WebhookSessionService) WithSettingsRepository(repo repositories.SettingsRepository) *WebhookSessionService {
	s.launcher.WithSettingsRepository(repo)
	return s
}

// WithGitHubApplicationUserResolver enables stable credential-owner resolution
// for GitHub webhook senders. Without a resolver the legacy login-name behavior
// is retained for compatibility with no-auth deployments.
func (s *WebhookSessionService) WithGitHubApplicationUserResolver(resolver GitHubApplicationUserResolver) *WebhookSessionService {
	s.githubUsers = resolver
	return s
}

// SessionCreationParams holds all parameters needed to create a session from a webhook delivery.
type SessionCreationParams struct {
	Webhook        *entities.Webhook
	Trigger        *entities.WebhookTrigger
	Payload        map[string]interface{}
	RawPayload     []byte
	Tags           map[string]string
	DefaultMessage string
	MountPayload   bool
}

// CreateSessionFromWebhook creates or reuses a session based on webhook and trigger configuration.
// Returns sessionID, sessionReused flag, and error.
//
// The ctx parameter is a plain context.Context (not echo.Context) so that this method can be
// called from background goroutines or unit tests without an HTTP request.
func (s *WebhookSessionService) CreateSessionFromWebhook(ctx context.Context, params SessionCreationParams) (string, bool, error) {
	webhook := params.Webhook
	trigger := params.Trigger
	if s.repo == nil || !webhook.ValidOwner() || trigger == nil {
		return "", false, fmt.Errorf("missing webhook grant")
	}
	current, readErr := s.repo.Get(ctx, webhook.ID())
	if readErr != nil || !current.ValidOwner() || current.Status() != entities.WebhookStatusActive || current.ID() != webhook.ID() || current.Revision() != webhook.Revision() || (!verified(ctx, current) && !auth.WebhookCommit[auth.WebhookExecute](ctx, current)) {
		return "", false, fmt.Errorf("webhook grant expired")
	}
	webhook = current
	found := false
	for _, candidate := range current.Triggers() {
		if candidate.ID() == trigger.ID() && candidate.Enabled() {
			trigger = &candidate
			found = true
			break
		}
	}
	if !found {
		return "", false, fmt.Errorf("trigger unavailable")
	}

	sessionConfig := configrender.MergeSessionConfigs(webhook.SessionConfig(), trigger.SessionConfig())

	ref := sessionReference(sessionConfig)
	if !fixedReferences(ref) {
		return "", false, fmt.Errorf("dynamic webhook destination")
	}
	if repo := params.Tags["repository"]; repo != "" {
		if configured := ref.Tags["repository"]; configured != "" && !strings.EqualFold(repo, configured) {
			return "", false, fmt.Errorf("repository outside webhook scope")
		}
		if ref.Params != nil && ref.Params.RepoFullName != "" && !strings.EqualFold(repo, ref.Params.RepoFullName) {
			return "", false, fmt.Errorf("repository outside webhook scope")
		}
	}
	var teams []string
	if s.refs != nil {
		var valid bool
		teams, valid = s.refs.ValidateAutomation(ctx, webhook.ID(), webhook.UserID(), webhook.Scope(), webhook.TeamID(), schedule.SessionConfig{}, ref, true)
		if !valid {
			return "", false, fmt.Errorf("webhook references unavailable")
		}
	}
	env, err := s.renderConfigMap(sessionConfig, params.Payload, func(sc *entities.WebhookSessionConfig) map[string]string {
		return sc.Environment()
	})
	if err != nil {
		return "", false, fmt.Errorf("failed to render environment variables: %w", err)
	}

	tags, err := s.renderConfigMap(sessionConfig, params.Payload, func(sc *entities.WebhookSessionConfig) map[string]string {
		return sc.Tags()
	})
	if err != nil {
		return "", false, fmt.Errorf("failed to render tags: %w", err)
	}

	// Merge caller-provided tags (webhook-type-specific metadata)
	for k, v := range params.Tags {
		tags[k] = v
	}
	// Render session params with template evaluation
	renderedParams, err := configrender.RenderSessionParams(sessionConfig, params.Payload)
	if err != nil {
		return "", false, fmt.Errorf("failed to render session params: %w", err)
	}
	credentialSource := resolveCredentialSource(tags, renderedParams)
	if (credentialSource == "github_sender" || credentialSource == "triggered_user") && (!verified(ctx, webhook) || webhook.WebhookType() != entities.WebhookTypeGitHub) {
		return "", false, fmt.Errorf("verified GitHub sender required")
	}
	tags["webhook_revision"], tags["webhook_id"], tags["trigger_id"] = webhook.Revision(), webhook.ID(), trigger.ID()
	triggeredUsername, err := s.resolveTriggeredUserID(ctx, tags, params.Payload, credentialSource)
	if err != nil {
		return "", false, err
	}
	applyTriggeredUserIDTags(tags, triggeredUsername, credentialSource)

	initialMessage, err := s.determineInitialMessage(sessionConfig, renderedParams, params.Payload, params.DefaultMessage)
	if err != nil {
		return "", false, err
	}

	// Determine session params fields from rendered params
	var githubToken, agentType, model, pool, managerID string
	var initialMessageWaitSecond *int
	var sessionTTL string
	if renderedParams != nil {
		githubToken = renderedParams.GithubToken
		agentType = renderedParams.AgentType
		model = renderedParams.Model
		pool = renderedParams.Pool
		managerID = renderedParams.ManagerID
		initialMessageWaitSecond = renderedParams.InitialMessageWaitSecond
		sessionTTL = sessionuc.ResolveSessionTTL(renderedParams)
	}

	// Sandbox is not a template field — read directly from the merged session config params.
	var sandbox *entities.SandboxParams
	var docker *entities.DockerParams
	var authProxy *bool
	if sessionConfig != nil && sessionConfig.Params() != nil {
		sandbox = sessionConfig.Params().Sandbox
		docker = sessionConfig.Params().Docker
		authProxy = sessionConfig.Params().AuthProxy
	}

	// Build repository info from tags
	sessionID := uuid.New().String()
	var repoInfo *entities.RepositoryInfo
	if repoFullName, ok := tags["repository"]; ok && repoFullName != "" {
		repoInfo = &entities.RepositoryInfo{
			FullName: repoFullName,
			CloneDir: sessionID,
			Branch:   strings.TrimSpace(tags["branch"]),
			PR:       firstNonEmptyTag(tags, "pr", "pr_number", "pull_request_number"),
		}
	}

	// Determine whether to mount the webhook payload
	var webhookPayload []byte
	if params.MountPayload || (sessionConfig != nil && sessionConfig.MountPayload()) {
		webhookPayload = params.RawPayload
	}

	// Resolve the reuse message (for existing-session route)
	var reuseMessage string
	if sessionConfig != nil && sessionConfig.ReuseMessageTemplate() != "" {
		if rendered, renderErr := configrender.RenderTemplate(sessionConfig.ReuseMessageTemplate(), params.Payload); renderErr == nil {
			reuseMessage = rendered
		} else {
			log.Printf("[WEBHOOK] Failed to render reuse message template: %v", renderErr)
		}
	}

	// Delegate reuse, limit-check, and session creation to LaunchUseCase.
	// Teams is resolved here so it is never accidentally omitted (fixes the bug where
	// webhook-triggered sessions were created without team-level settings injection).
	var sessionProfileID string
	if sessionConfig != nil {
		sessionProfileID = sessionConfig.SessionProfileID()
	}
	var verifiedRepository string
	if verified(ctx, current) && current.WebhookType() == entities.WebhookTypeGitHub {
		verifiedRepository = params.Tags["repository"]
	}
	result, err := s.launcher.Launch(ctx, sessionID, sessionuc.LaunchRequest{
		AutonomousLaunch:         true,
		VerifiedWebhook:          verified(ctx, current),
		UserID:                   webhook.UserID(),
		TriggeredUserID:          triggeredUsername,
		Scope:                    webhook.Scope(),
		TeamID:                   webhook.TeamID(),
		Teams:                    sessionuc.ResolveTeams(webhook.Scope(), webhook.TeamID(), teams),
		Environment:              env,
		Tags:                     tags,
		InitialMessage:           initialMessage,
		GithubToken:              githubToken,
		AgentType:                agentType,
		Model:                    model,
		Pool:                     pool,
		ManagerID:                managerID,
		InitialMessageWaitSecond: initialMessageWaitSecond,
		Sandbox:                  sandbox,
		Docker:                   docker,
		AuthProxy:                authProxy,
		SessionTTL:               sessionTTL,
		CredentialSource:         credentialSource,
		RepoInfo:                 repoInfo,
		VerifiedGitHubRepository: verifiedRepository,
		WebhookPayload:           webhookPayload,
		SessionProfileID:         sessionProfileID,
		ReuseSession:             sessionConfig != nil && sessionConfig.ReuseSession(),
		ReuseMatchTags:           tags,
		ReuseMessage:             reuseMessage,
		StopBeforeReuse:          true,
		DeferReuseToStart:        true,
		MaxSessions:              webhook.MaxSessions(),
		LimitMatchTags:           map[string]string{"webhook_id": webhook.ID()},
	})
	if err != nil {
		return "", false, fmt.Errorf("failed to create session: %w", err)
	}

	return result.SessionID, result.SessionReused, nil
}

func (s *WebhookSessionService) resolveTriggeredUserID(ctx context.Context, tags map[string]string, payload map[string]interface{}, credentialSource string) (string, error) {
	username := resolveTriggeredUsername(tags, payload, credentialSource)
	if credentialSource != "github_sender" || s.githubUsers == nil {
		return username, nil
	}
	senderID, err := strconv.ParseInt(strings.TrimSpace(tags["github_sender_id"]), 10, 64)
	if err != nil || senderID <= 0 {
		return username, nil
	}
	userID, err := s.githubUsers.ResolveApplicationUserIDForGitHubUser(ctx, senderID, username)
	if err != nil {
		return "", fmt.Errorf("failed to resolve GitHub webhook sender credential owner: %w", err)
	}
	if strings.TrimSpace(userID) == "" {
		return username, nil
	}
	return strings.TrimSpace(userID), nil
}

// applyTriggeredUsernameTags resolves the external actor selected by the
// credential source and records the canonical value in the session tags.
func applyTriggeredUsernameTags(tags map[string]string, payload map[string]interface{}, credentialSource string) string {
	username := resolveTriggeredUsername(tags, payload, credentialSource)
	applyTriggeredUserIDTags(tags, username, credentialSource)
	return username
}

func applyTriggeredUserIDTags(tags map[string]string, userID, credentialSource string) {
	if credentialSource == "triggered_user" && userID != "" && strings.TrimSpace(tags["username"]) == "" {
		tags["username"] = userID
	}
	tags["triggered_user_id"] = userID
}

func resolveCredentialSource(tags map[string]string, params *entities.SessionParams) string {
	if source := strings.TrimSpace(tags["credential_source"]); source != "" {
		return source
	}
	if params != nil {
		return params.CredentialSource
	}
	return ""
}

// resolveTriggeredUsername uses an explicitly configured username first. When
// triggered_user credentials are requested without one, it falls back to the
// webhook actor: GitHub's sender, then a top-level user for custom webhooks.
func resolveTriggeredUsername(tags map[string]string, payload map[string]interface{}, credentialSource string) string {
	if credentialSource == "github_sender" {
		return strings.TrimSpace(tags["github_sender"])
	}
	if username := strings.TrimSpace(tags["username"]); username != "" {
		return username
	}
	if credentialSource != "triggered_user" {
		return ""
	}

	for _, key := range []string{"sender", "user"} {
		if username := usernameFromPayloadActor(payload, key); username != "" {
			return username
		}
	}
	return ""
}

func usernameFromPayloadActor(payload map[string]interface{}, actorKey string) string {
	actor, ok := payload[actorKey].(map[string]interface{})
	if !ok {
		return ""
	}
	username, _ := actor["login"].(string)
	return strings.TrimSpace(username)
}

// RecordDelivery records a webhook delivery event.
func (s *WebhookSessionService) RecordDelivery(ctx context.Context, webhookID, deliveryID string, status entities.DeliveryStatus, trigger *entities.WebhookTrigger, sessionID string, sessionReused bool, deliveryErr error) error {
	current, readErr := s.repo.Get(ctx, webhookID)
	if readErr != nil || !verified(ctx, current) || current.ID() != webhookID {
		return fmt.Errorf("invalid delivery authorization")
	}

	record := entities.NewWebhookDeliveryRecord(deliveryID, status)
	if trigger != nil {
		record.SetMatchedTrigger(trigger.ID())
	}
	if sessionID != "" {
		record.SetSessionID(sessionID)
	}
	record.SetSessionReused(sessionReused)
	if deliveryErr != nil {
		record.SetError("webhook delivery failed")
	}
	// Custom webhooks do not have a provider delivery ID and retain their
	// historical append-only delivery metadata behavior.
	if strings.TrimSpace(deliveryID) == "" {
		return s.repo.RecordDelivery(ctx, webhookID, record)
	}
	repo, ok := s.repo.(repositories.WebhookDeliveryRepository)
	if !ok {
		return fmt.Errorf("repository does not support durable delivery completion")
	}
	if err := repo.CompleteDelivery(ctx, webhookID, record); err != nil {
		return err
	}
	return nil
}

// ClaimDelivery atomically claims a GitHub delivery ID before any session side
// effect. A duplicate returns the original claim and must not be processed.
func (s *WebhookSessionService) ClaimDelivery(ctx context.Context, webhookID, deliveryID string) (*entities.WebhookDeliveryRecord, bool, error) {
	current, readErr := s.repo.Get(ctx, webhookID)
	if readErr != nil || !verified(ctx, current) || current.ID() != webhookID {
		return nil, false, fmt.Errorf("invalid delivery authorization")
	}

	if strings.TrimSpace(deliveryID) == "" {
		return nil, false, fmt.Errorf("delivery ID is required")
	}
	repo, ok := s.repo.(repositories.WebhookDeliveryRepository)
	if !ok {
		return nil, false, fmt.Errorf("webhook repository does not support delivery claims")
	}
	return repo.ClaimDelivery(ctx, webhookID, deliveryID)
}

// SortTriggersByPriority returns a copy of triggers sorted by priority (lower number = higher priority).
func SortTriggersByPriority(triggers []entities.WebhookTrigger) []entities.WebhookTrigger {
	sorted := make([]entities.WebhookTrigger, len(triggers))
	copy(sorted, triggers)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Priority() < sorted[j].Priority()
	})
	return sorted
}

// IsSessionLimitError checks whether an error represents a session limit being reached.
func IsSessionLimitError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "session limit reached")
}

// DryRunResult holds the computed configuration from a dry-run test.
type DryRunResult struct {
	InitialMessage string
	Tags           map[string]string
	Environment    map[string]string
	Error          string
}

// DryRunSessionConfig evaluates all template rendering and config merging
// without creating a session. Returns the computed configuration.
func (s *WebhookSessionService) DryRunSessionConfig(params SessionCreationParams) (*DryRunResult, error) {
	webhook := params.Webhook
	trigger := params.Trigger

	sessionConfig := configrender.MergeSessionConfigs(webhook.SessionConfig(), trigger.SessionConfig())

	env, err := s.renderConfigMap(sessionConfig, params.Payload, func(sc *entities.WebhookSessionConfig) map[string]string {
		return sc.Environment()
	})
	if err != nil {
		return &DryRunResult{Error: fmt.Sprintf("failed to render environment variables: %v", err)}, nil
	}

	tags, err := s.renderConfigMap(sessionConfig, params.Payload, func(sc *entities.WebhookSessionConfig) map[string]string {
		return sc.Tags()
	})
	if err != nil {
		return &DryRunResult{Error: fmt.Sprintf("failed to render tags: %v", err)}, nil
	}

	// Merge caller-provided tags
	for k, v := range params.Tags {
		tags[k] = v
	}

	renderedParams, err := configrender.RenderSessionParams(sessionConfig, params.Payload)
	if err != nil {
		return &DryRunResult{Error: fmt.Sprintf("failed to render session params: %v", err)}, nil
	}
	credentialSource := resolveCredentialSource(tags, renderedParams)
	applyTriggeredUsernameTags(tags, params.Payload, credentialSource)

	initialMessage, err := s.determineInitialMessage(sessionConfig, renderedParams, params.Payload, params.DefaultMessage)
	if err != nil {
		return &DryRunResult{Error: fmt.Sprintf("failed to render initial message: %v", err)}, nil
	}

	return &DryRunResult{
		InitialMessage: initialMessage,
		Tags:           tags,
		Environment:    env,
	}, nil
}

// renderConfigMap renders either environment or tags from session config.
func (s *WebhookSessionService) renderConfigMap(
	sessionConfig *entities.WebhookSessionConfig,
	payload map[string]interface{},
	getter func(*entities.WebhookSessionConfig) map[string]string,
) (map[string]string, error) {
	if sessionConfig == nil {
		return make(map[string]string), nil
	}
	values := getter(sessionConfig)
	if values == nil {
		return make(map[string]string), nil
	}
	return configrender.RenderTemplateMap(values, payload)
}

// determineInitialMessage determines the initial message to use for a session.
// Priority: params.message > initial_message_template > defaultMessage
func (s *WebhookSessionService) determineInitialMessage(
	sessionConfig *entities.WebhookSessionConfig,
	renderedParams *entities.SessionParams,
	payload map[string]interface{},
	defaultMessage string,
) (string, error) {
	if renderedParams != nil && renderedParams.Message != "" {
		return renderedParams.Message, nil
	}

	if sessionConfig != nil && sessionConfig.InitialMessageTemplate() != "" {
		msg, err := configrender.RenderTemplate(sessionConfig.InitialMessageTemplate(), payload)
		if err != nil {
			return "", fmt.Errorf("failed to render initial message template: %w", err)
		}
		return msg, nil
	}

	return defaultMessage, nil
}

func firstNonEmptyTag(tags map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(tags[key]); value != "" {
			return value
		}
	}
	return ""
}
