package controllers

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/core/configrender"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

// admitWebhook consumes the execution ID once, then checks the active revision
// again so that a concurrent edit during claim cannot redirect the request.
func (c *SessionController) admitWebhook(ctx context.Context, x executiontoken.ExecutionClaims, r entities.StartRequest) bool {
	repo, ok := c.githubWebhookRepo.(repositories.WebhookDeliveryRepository)
	if !ok || ctx.Err() != nil || x.SlackBotID != "" || x.ScheduleID != "" || x.ExecutionID == "" || x.SessionID == "" || x.WebhookRevision == "" || x.WebhookTriggerID == "" || x.WebhookRequestHash == "" || x.WebhookRequestHash != executiontoken.WebhookRequestDigest(r) || r.Tags["webhook_id"] != x.WebhookID || r.Tags["trigger_id"] != x.WebhookTriggerID || r.Tags["webhook_revision"] != x.WebhookRevision || r.Scope != x.Scope || r.TeamID != x.TeamID {
		return false
	}
	current := func() bool {
		w, err := c.githubWebhookRepo.Get(ctx, x.WebhookID)
		if err != nil || !w.ValidOwner() || w.ID() != x.WebhookID || w.Status() != entities.WebhookStatusActive || w.Revision() != x.WebhookRevision || w.Scope() != x.Scope || w.TeamID() != x.TeamID || w.UserID() != x.UserID {
			return false
		}
		for _, t := range w.Triggers() {
			if t.ID() == x.WebhookTriggerID {
				if x.WebhookSecretRefsHash != "" {
					cfg := configrender.MergeSessionConfigs(w.SessionConfig(), t.SessionConfig())
					if w.WebhookType() != entities.WebhookTypeGitHub || cfg == nil || cfg.SessionProfileID() == "" || cfg.SessionProfileID() != r.SessionProfileID {
						return false
					}
				}
				if x.WebhookProfileRolesHash != "" {
					cfg := configrender.MergeSessionConfigs(w.SessionConfig(), t.SessionConfig())
					if cfg != nil && cfg.SessionProfileID() != "" && cfg.SessionProfileID() != r.SessionProfileID {
						return false
					}
				}
				return t.Enabled()
			}
		}
		return false
	}
	if !current() {
		return false
	}
	w, err := c.githubWebhookRepo.Get(ctx, x.WebhookID)
	if err != nil || !w.ValidOwner() || w.Revision() != x.WebhookRevision {
		return false
	}
	ctx = repositories.BindWebhookDispatch(ctx, w, "start", "start:"+x.ExecutionID, []byte(x.WebhookRequestHash))
	_, fresh, err := repo.ClaimDelivery(ctx, x.WebhookID, "start:"+x.ExecutionID)
	return err == nil && fresh && current() && ctx.Err() == nil
}

type webhookRolesKey struct{}

// WebhookProfileRolesAuthorized is bound only after one-time webhook admission
// and profile resolution. Bind the grant to this exact session and owner.
func WebhookProfileRolesAuthorized(ctx context.Context, id, user string, req *entities.StartRequest) bool {
	x, ok := ctx.Value(webhookRolesKey{}).(executiontoken.ExecutionClaims)
	return ok && ctx.Err() == nil && x.SessionID == id && x.UserID == user && x.Scope == req.Scope && x.TeamID == req.TeamID &&
		x.WebhookProfileRolesHash != "" && x.WebhookProfileRolesHash == executiontoken.WebhookProfileRolesDigest(req.ResolvedSessionProfileID, req.ProfileAPITokenRoles, req.ProfileAuthorizedTeamIDs)
}
