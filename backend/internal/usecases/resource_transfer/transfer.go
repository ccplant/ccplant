package resource_transfer

import (
	"context"
	"fmt"
	"log"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type ResourceType string

const (
	ResourceWebhook        ResourceType = "webhook"
	ResourceSlackBot       ResourceType = "slackbot"
	ResourceSessionProfile ResourceType = "session_profile"
	ResourceSandboxPolicy  ResourceType = "sandbox_policy"
)

type Request struct {
	ResourceType ResourceType
	ResourceID   string
	TargetScope  entities.ResourceScope
	TargetUserID string
	TargetTeamID string
	DryRun       bool
	Actor        *entities.User
}

type Endpoint struct {
	Scope  entities.ResourceScope `json:"scope"`
	UserID string                 `json:"user_id,omitempty"`
	TeamID string                 `json:"team_id,omitempty"`
}

type Result struct {
	ResourceType     ResourceType `json:"resource_type"`
	ResourceID       string       `json:"resource_id"`
	TargetResourceID string       `json:"target_resource_id,omitempty"`
	From             Endpoint     `json:"from"`
	To               Endpoint     `json:"to"`
	Status           string       `json:"status"`
	DryRun           bool         `json:"dry_run"`
	Warnings         []string     `json:"warnings,omitempty"`
}

type UseCase struct {
	webhookRepo        portrepos.WebhookRepository
	slackBotRepo       portrepos.SlackBotRepository
	sessionProfileRepo portrepos.SessionProfileRepository
	sandboxPolicyRepo  portrepos.SandboxPolicyRepository
}

type Option func(*UseCase)

func New(opts ...Option) *UseCase {
	uc := &UseCase{}
	for _, opt := range opts {
		opt(uc)
	}
	return uc
}

func WithWebhookRepository(repo portrepos.WebhookRepository) Option {
	return func(uc *UseCase) { uc.webhookRepo = repo }
}

func WithSlackBotRepository(repo portrepos.SlackBotRepository) Option {
	return func(uc *UseCase) { uc.slackBotRepo = repo }
}

func WithSessionProfileRepository(repo portrepos.SessionProfileRepository) Option {
	return func(uc *UseCase) { uc.sessionProfileRepo = repo }
}

func WithSandboxPolicyRepository(repo portrepos.SandboxPolicyRepository) Option {
	return func(uc *UseCase) { uc.sandboxPolicyRepo = repo }
}

func (uc *UseCase) Transfer(ctx context.Context, req Request) (Result, error) {
	if req.Actor == nil {
		return Result{}, fmt.Errorf("authentication required")
	}
	if req.ResourceID == "" {
		return Result{}, fmt.Errorf("resource_id is required")
	}
	if req.TargetScope == "" {
		req.TargetScope = entities.ScopeUser
	}
	targetUserID := req.TargetUserID
	if req.TargetScope == entities.ScopeUser && targetUserID == "" {
		targetUserID = string(req.Actor.ID())
	}
	if req.TargetScope == entities.ScopeTeam && targetUserID == "" {
		targetUserID = string(req.Actor.ID())
	}
	if err := authorizeTarget(req.Actor, req.TargetScope, targetUserID, req.TargetTeamID); err != nil {
		return Result{}, err
	}

	switch req.ResourceType {
	case ResourceWebhook:
		return uc.transferWebhook(ctx, req, targetUserID)
	case ResourceSlackBot:
		return uc.transferSlackBot(ctx, req, targetUserID)
	case ResourceSessionProfile:
		return uc.transferSessionProfile(ctx, req, targetUserID)
	case ResourceSandboxPolicy:
		return uc.transferSandboxPolicy(ctx, req, targetUserID)
	default:
		return Result{}, fmt.Errorf("unsupported resource_type: %s", req.ResourceType)
	}
}

func authorizeTarget(actor *entities.User, scope entities.ResourceScope, userID, teamID string) error {
	switch scope {
	case entities.ScopeUser:
		if userID == "" {
			return fmt.Errorf("target_user_id is required when target_scope is user")
		}
		if !actor.OwnsResource(entities.UserID(userID)) {
			return fmt.Errorf("cannot transfer to another user")
		}
	case entities.ScopeTeam:
		if teamID == "" {
			return fmt.Errorf("target_team_id is required when target_scope is team")
		}
		if !actor.CanAccessTeam(teamID) {
			return fmt.Errorf("you are not a member of target team")
		}
	default:
		return fmt.Errorf("target_scope must be user or team")
	}
	return nil
}

func canModify(actor *entities.User, ownerID string, scope entities.ResourceScope, teamID string, targetScope entities.ResourceScope) bool {
	if scope == entities.ScopeTeam {
		// Moving a shared asset into a personal scope is a destructive ownership
		// change and is reserved for administrators.
		if targetScope == entities.ScopeUser {
			return actor.IsAdmin()
		}
		return actor.CanAccessTeam(teamID)
	}
	return actor.OwnsResource(entities.UserID(ownerID))
}

func endpoint(scope entities.ResourceScope, ownerID, teamID string) Endpoint {
	if scope == "" {
		scope = entities.ScopeUser
	}
	if scope == entities.ScopeTeam {
		return Endpoint{Scope: scope, TeamID: teamID}
	}
	return Endpoint{Scope: scope, UserID: ownerID}
}

func result(req Request, from Endpoint, targetUserID string) Result {
	to := endpoint(req.TargetScope, targetUserID, req.TargetTeamID)
	status := "transferred"
	if req.DryRun {
		status = "dry_run"
	}
	return Result{
		ResourceType: req.ResourceType,
		ResourceID:   req.ResourceID,
		From:         from,
		To:           to,
		Status:       status,
		DryRun:       req.DryRun,
	}
}

func transferOwnership(ctx context.Context, repo any, id string, from Endpoint, target portrepos.ResourceOwnership, fallback func()) error {
	if atomicRepo, ok := repo.(portrepos.ResourceOwnershipTransferRepository); ok {
		return atomicRepo.TransferOwnership(ctx, id, portrepos.ResourceOwnership{
			Scope: from.Scope, OwnerID: from.UserID, TeamID: from.TeamID,
		}, target)
	}
	fallback()
	return nil
}

func (uc *UseCase) transferWebhook(ctx context.Context, req Request, targetUserID string) (Result, error) {
	if uc.webhookRepo == nil {
		return Result{}, fmt.Errorf("webhook repository is not configured")
	}
	w, err := uc.webhookRepo.Get(ctx, req.ResourceID)
	if err != nil {
		return Result{}, err
	}
	actor, ok := auth.WebhookActor(ctx, entities.PermissionWebhookTransfer)
	grant, allowed := auth.IssueWebhook[auth.WebhookTransfer](ctx, req.ResourceID, w)
	if !ok || !allowed || actor.StorageIdentity().ActorID != string(req.Actor.ID()) || targetUserID != string(req.Actor.ID()) || !actor.WebhookScope(req.TargetScope, targetUserID, req.TargetTeamID) || !canModify(req.Actor, w.UserID(), w.Scope(), w.TeamID(), req.TargetScope) {
		return Result{}, fmt.Errorf("access denied")
	}
	ctx, ok = auth.BindWebhookTransfer(ctx, grant, w, req.TargetScope, targetUserID, req.TargetTeamID)
	if !ok {
		return Result{}, fmt.Errorf("access denied")
	}
	res := result(req, endpoint(w.Scope(), w.UserID(), w.TeamID()), targetUserID)
	res.Warnings = append(res.Warnings, "resources referenced by this webhook are not transferred automatically")
	if req.DryRun {
		return res, nil
	}
	repo, ok := uc.webhookRepo.(portrepos.ResourceOwnershipTransferRepository)
	if !ok {
		return Result{}, fmt.Errorf("atomic webhook transfer unavailable")
	}
	err = repo.TransferOwnership(ctx, req.ResourceID, portrepos.ResourceOwnership{Scope: w.Scope(), OwnerID: w.UserID(), TeamID: w.TeamID()}, portrepos.ResourceOwnership{Scope: req.TargetScope, OwnerID: targetUserID, TeamID: req.TargetTeamID})
	if err != nil {
		return Result{}, err
	}
	log.Printf("[RESOURCE_TRANSFER] actor=%s type=%s id=%s from=%+v to=%+v", req.Actor.ID(), req.ResourceType, req.ResourceID, res.From, res.To)
	return res, nil
}

func (uc *UseCase) transferSlackBot(ctx context.Context, req Request, targetUserID string) (Result, error) {
	if uc.slackBotRepo == nil {
		return Result{}, fmt.Errorf("slackbot repository is not configured")
	}
	b, grant, err := auth.LoadSlackBot[auth.SlackBotTransfer](ctx, req.ResourceID, uc.slackBotRepo.Get)
	if err == auth.ErrSlackBotDenied {
		return Result{}, fmt.Errorf("access denied")
	}
	if err != nil {
		return Result{}, err
	}
	actor, ok := auth.SlackBotActor(ctx, entities.PermissionSlackBotTransfer)
	allowed := grant.Matches(ctx, b)
	if !ok || !allowed || actor.StorageIdentity().ActorID != string(req.Actor.ID()) || targetUserID != string(req.Actor.ID()) || !canModify(req.Actor, b.UserID(), b.Scope(), b.TeamID(), req.TargetScope) {
		return Result{}, fmt.Errorf("access denied")
	}
	ctx, ok = auth.BindSlackBotTransfer(ctx, grant, b, req.TargetScope, targetUserID, req.TargetTeamID)
	if !ok {
		return Result{}, fmt.Errorf("access denied")
	}
	res := result(req, endpoint(b.Scope(), b.UserID(), b.TeamID()), targetUserID)
	res.Warnings = append(res.Warnings, "resources referenced by this slackbot are not transferred automatically")
	if b.SettingsSecretID() != "" {
		res.Warnings = append(res.Warnings, "the Settings Secret reference will be removed and the bot paused")
	}
	if req.DryRun {
		return res, nil
	}
	err = transferOwnership(ctx, uc.slackBotRepo, req.ResourceID, res.From, portrepos.ResourceOwnership{
		Scope: req.TargetScope, OwnerID: targetUserID, TeamID: req.TargetTeamID,
	}, func() { b.SetOwnership(req.TargetScope, targetUserID, req.TargetTeamID) })
	if err == nil {
		if _, atomic := uc.slackBotRepo.(portrepos.ResourceOwnershipTransferRepository); !atomic {
			err = uc.slackBotRepo.Update(ctx, b)
		}
	}
	if err != nil {
		return Result{}, err
	}
	log.Printf("[RESOURCE_TRANSFER] actor=%s type=%s id=%s from=%+v to=%+v", req.Actor.ID(), req.ResourceType, req.ResourceID, res.From, res.To)
	return res, nil
}

func (uc *UseCase) transferSessionProfile(ctx context.Context, req Request, targetUserID string) (Result, error) {
	if uc.sessionProfileRepo == nil {
		return Result{}, fmt.Errorf("session profile repository is not configured")
	}
	p, err := uc.sessionProfileRepo.Get(ctx, req.ResourceID)
	if err != nil {
		return Result{}, err
	}
	res := result(req, endpoint(p.Scope(), p.UserID(), p.TeamID()), targetUserID)
	profileConfig := p.Config()
	if profileConfig.SlackPosting() != nil {
		res.Warnings = append(res.Warnings, "Slack posting settings will be removed from the copy")
	}
	detachSecretReferences := p.Scope() == entities.ScopeUser && req.TargetScope == entities.ScopeTeam && (len(profileConfig.SecretIDs()) > 0 || len(profileConfig.EffectiveCompatibleAPISecretIDs()) > 0)
	if detachSecretReferences {
		res.Warnings = append(res.Warnings, "settings secret references will be removed from the team copy of a personal session profile")
	}
	copied := entities.NewSessionProfile(uuid.New().String(), p.Name(), targetUserID)
	copied.SetDescription(p.Description())
	copied.SetOwnership(req.TargetScope, targetUserID, req.TargetTeamID)
	grant, allowed := auth.AuthorizeProfileCopy(ctx, p, copied)
	if !allowed {
		return Result{}, fmt.Errorf("access denied")
	}
	if req.DryRun {
		return res, nil
	}
	copied.SetIsDefault(p.IsDefault())
	copied.SetSelectorTags(p.SelectorTags())
	copied.SetSelectorRepositories(p.SelectorRepositories())
	cfg := p.Config()
	if detachSecretReferences {
		cfg.SetSecretIDs(nil)
		cfg.SecretKeys = nil
		cfg.SetCompatibleAPISecretID("")
		cfg.SetCompatibleAPISecretIDs(nil)
	}
	cfg.SetSlackPosting(nil)
	copied.SetConfig(cfg)
	copier, ok := uc.sessionProfileRepo.(portrepos.SessionProfileCopier)
	if !ok {
		return Result{}, fmt.Errorf("session profile copying is not configured")
	}
	if err := copier.Copy(ctx, p, copied, grant); err != nil {
		return Result{}, err
	}
	res.Status = "copied"
	res.TargetResourceID = copied.ID()
	log.Printf("[RESOURCE_COPY] actor=%s type=%s source_id=%s target_id=%s from=%+v to=%+v", req.Actor.ID(), req.ResourceType, req.ResourceID, copied.ID(), res.From, res.To)
	return res, nil
}

func (uc *UseCase) transferSandboxPolicy(ctx context.Context, req Request, targetUserID string) (Result, error) {
	if uc.sandboxPolicyRepo == nil {
		return Result{}, fmt.Errorf("sandbox policy repository is not configured")
	}
	p, err := uc.sandboxPolicyRepo.GetByID(ctx, req.ResourceID)
	if err != nil {
		return Result{}, err
	}
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || !actor.HasPermission(entities.PermissionSandboxPolicyTransfer) || !canModify(req.Actor, p.OwnerID(), p.Scope(), p.TeamID(), req.TargetScope) {
		return Result{}, fmt.Errorf("access denied")
	}
	res := result(req, endpoint(p.Scope(), p.OwnerID(), p.TeamID()), targetUserID)
	res.Warnings = append(res.Warnings, "resources referencing this sandbox policy are not transferred automatically")
	target := portrepos.ResourceOwnership{Scope: req.TargetScope, OwnerID: targetUserID}
	if req.TargetScope == entities.ScopeTeam {
		target.TeamID = req.TargetTeamID
	}
	grant, allowed := auth.AuthorizeSandboxPolicyDomainsRebind(ctx, p, target.Scope, target.OwnerID, target.TeamID)
	if !allowed {
		return Result{}, fmt.Errorf("access denied")
	}
	if req.DryRun {
		return res, nil
	}
	repo, ok := uc.sandboxPolicyRepo.(portrepos.SandboxPolicyDomainTransferRepository)
	if !ok {
		return Result{}, fmt.Errorf("sandbox policy transfer is not configured")
	}
	err = repo.TransferSandboxPolicy(ctx, p.ID(), target, grant)
	if err != nil {
		return Result{}, err
	}
	log.Printf("[RESOURCE_TRANSFER] actor=%s type=%s id=%s from=%+v to=%+v", req.Actor.ID(), req.ResourceType, req.ResourceID, res.From, res.To)
	return res, nil
}
