package controllers

import (
	"context"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

func slackDeliveryWorker(c echo.Context) bool {
	p, ok := serviceauth.FromContext(c.Request().Context())
	return ok && p.Kind() == serviceauth.SlackWorker
}

func (wc *WorkerControlController) deliveryBinding(ctx context.Context, id string, a slackAssignmentRequest, reply string, purpose entities.DeliveryDestination) (entities.DeliveryBinding, error) {
	var b entities.DeliveryBinding
	session, err := wc.slackSession(ctx, id)
	if err != nil || session.ID() != id || session.UserID() == "" || !slackPostingSessionActive(session.Status()) || validateSlackSessionAssignment(session, a) != nil {
		return b, echo.ErrForbidden
	}
	bot, err := wc.slackBotForRequest(ctx, a.SlackBotID, a.WorkspaceID, a.MemberID)
	if err != nil || bot == nil || bot.ID() != a.SlackBotID || bot.Status() != entities.SlackBotStatusActive || bot.UserID() != session.UserID() || bot.Scope() != session.Scope() || bot.TeamID() != session.TeamID() || !wc.slackIdentityAllowed(ctx, bot, a.WorkspaceID, a.MemberID) {
		return b, echo.ErrForbidden
	}
	if !validPostingScope(bot.Scope(), bot.TeamID()) {
		return b, echo.ErrForbidden
	}
	if reply != "" && reply != a.MemberID && (purpose != entities.DeliveryDestinationAgent || bot.PersonalFeaturesEnabled() || !entities.IsSharedSlackThread(a.Channel, a.ThreadTS) || !wc.slackIdentityAllowed(ctx, bot, a.WorkspaceID, reply)) {
		return b, echo.ErrForbidden
	}
	b = entities.DeliveryBinding{BotID: bot.ID(), Channel: a.Channel, ThreadTS: a.ThreadTS, WorkspaceID: a.WorkspaceID, MemberID: a.MemberID, ReplyMemberID: reply, Owner: session.UserID(), Team: session.TeamID(), Scope: session.Scope(), SessionStarted: session.StartedAt().UnixNano(), Purpose: purpose}
	home := strings.HasPrefix(bot.ID(), slackHomeBotIDPrefix)
	if !home {
		b.BotRevision = bot.Revision()
		b.BotVersion = bot.UpdatedAt().UnixNano()
		b.BotCreated = bot.CreatedAt().UnixNano()
	}
	if home || bot.SettingsSecretID() != "" {
		if wc.settings == nil {
			return b, echo.ErrForbidden
		}
		owner := bot.UserID()
		if bot.Scope() == entities.ScopeTeam {
			owner = bot.TeamID()
		}
		settings, err := wc.settings.FindByName(settingsaccess.Slack(ctx, owner), owner)
		if err != nil || settings == nil {
			return b, echo.ErrForbidden
		}
		b.SettingsVersion = settings.UpdatedAt().UnixNano()
	}
	return b, nil
}

func (wc *WorkerControlController) currentDelivery(ctx context.Context, d *entities.Delivery) bool {
	b := d.Binding
	if b.Digest == "" || b.Digest != d.DeliveryDigest() || b.Purpose != d.Destination {
		return false
	}
	current, err := wc.deliveryBinding(ctx, d.SessionID, slackAssignmentRequest{b.BotID, b.Channel, b.ThreadTS, b.WorkspaceID, b.MemberID}, b.ReplyMemberID, b.Purpose)
	b.Digest = ""
	return err == nil && current == b
}

func (wc *WorkerControlController) queueDelivery(c echo.Context, req enqueueDeliveryRequest, d *entities.Delivery) error {
	ctx := c.Request().Context()
	binding, err := wc.deliveryBinding(ctx, d.SessionID, req.assignment(), req.ReplyMemberID, d.Destination)
	if err != nil {
		return err
	}
	if strings.TrimSpace(d.TraceID) == "" {
		d.TraceID = d.IdempotencyKey
	}
	d.Binding = binding
	d.Binding.Digest = d.DeliveryDigest()
	op := repositories.QueueSlack
	if d.Destination == entities.DeliveryDestinationAgent {
		op = repositories.QueueAgent
	}
	ctx = repositories.AuthorizeDelivery(ctx, op, wc.currentDelivery, d)
	stored, _, err := wc.deliveries.Enqueue(ctx, d)
	if err != nil {
		return echo.ErrConflict
	}
	return c.JSON(http.StatusAccepted, deliveryObservation{ID: stored.ID, Status: stored.Status})
}

func (wc *WorkerControlController) SlackDispatchDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	var req struct {
		Owner, Digest string
		Generation    int64
	}
	if wc.deliveries == nil || c.Bind(&req) != nil || req.Owner == "" || req.Generation <= 0 || req.Digest == "" {
		return echo.ErrBadRequest
	}
	id := c.Param("deliveryId")
	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.DispatchDelivery, wc.currentDelivery, id, req.Owner, req.Generation, req.Digest)
	if wc.deliveries.Dispatch(ctx, id, req.Owner, req.Generation, req.Digest) != nil {
		return echo.ErrConflict
	}
	return c.NoContent(http.StatusNoContent)
}
