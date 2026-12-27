package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	da "github.com/takutakahashi/agentapi-proxy/internal/deliveryauth"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

// resolveDelivery reconstructs the two endpoints from the current bot and
// authoritative session assignment, including the identity behind shared replies.
func (wc *WorkerControlController) resolveDelivery(ctx context.Context, id string, dest entities.DeliveryDestination, a slackAssignmentRequest, reply string, body []byte) (entities.DeliveryBinding, bool) {
	var empty entities.DeliveryBinding
	if !da.Slack(ctx) || id == "" || len(body) == 0 {
		return empty, false
	}
	var route *repositories.SessionRoute
	var err error
	if wc.routes != nil {
		route, err = freshSessionRoute(ctx, wc.routes, id)
		if err != nil {
			return empty, false
		}
	}
	var session entities.Session
	if route != nil {
		session = sessionFromRoute(route)
	} else {
		session = wc.manager.GetSession(id)
	}
	if session == nil || session.ID() != id || session.UserID() == "" || session.UserID() == "anonymous" || !validPostingScope(session.Scope(), session.TeamID()) || !slackPostingSessionActive(session.Status()) || session.Tags()["slack_delivery_transport"] != "worker-rpc-v1" || validateSlackSessionAssignment(session, a) != nil {
		return empty, false
	}
	bot, err := wc.slackBotForRequest(ctx, a.SlackBotID, a.WorkspaceID, a.MemberID)
	if err != nil || bot == nil || bot.ID() != a.SlackBotID || bot.Status() != entities.SlackBotStatusActive || bot.UserID() != session.UserID() || bot.Scope() != session.Scope() || bot.TeamID() != session.TeamID() || !wc.slackIdentityAllowed(ctx, bot, a.WorkspaceID, a.MemberID) {
		return empty, false
	}
	if reply != "" && reply != a.MemberID && (dest != entities.DeliveryDestinationAgent || bot.PersonalFeaturesEnabled() || !entities.IsSharedSlackThread(a.Channel, a.ThreadTS) || !wc.slackIdentityAllowed(ctx, bot, a.WorkspaceID, reply)) {
		return empty, false
	}
	created, revision := bot.CreatedAt(), bot.UpdatedAt()
	if strings.HasPrefix(a.SlackBotID, slackHomeBotIDPrefix) {
		settings, err := resolveSlackHomeSettingsForWorker(ctx, wc.settings, a.WorkspaceID, a.MemberID)
		if err != nil || settings.Name() != session.UserID() {
			return empty, false
		}
		created, revision = settings.CreatedAt(), settings.UpdatedAt()
	}
	if created.IsZero() || revision.IsZero() {
		return empty, false
	}
	b := entities.DeliveryBinding{Source: "slack-worker", Purpose: dest, SessionID: id, SessionStarted: session.StartedAt().UnixNano(), UserID: session.UserID(), TeamID: session.TeamID(), Scope: session.Scope(), BotID: a.SlackBotID, Workspace: a.WorkspaceID, Channel: a.Channel, Thread: a.ThreadTS, Member: a.MemberID, ReplyMember: reply, BotCreated: created.UnixNano(), Revision: revision.UnixNano(), PayloadHash: fmt.Sprintf("%x", sha256.Sum256(body))}
	if !strings.HasPrefix(bot.ID(), slackHomeBotIDPrefix) {
		b.BotRevision = bot.Revision()
		if bot.SettingsSecretID() != "" {
			if wc.settings == nil {
				return empty, false
			}
			owner := bot.UserID()
			if bot.Scope() == entities.ScopeTeam {
				owner = bot.TeamID()
			}
			settings, err := wc.settings.FindByName(settingsaccess.Slack(ctx, owner), owner)
			if err != nil || settings == nil || settings.Name() != owner || settings.UpdatedAt().IsZero() {
				return empty, false
			}
			b.SettingsVersion = settings.UpdatedAt().UnixNano()
		}
	}
	if route != nil {
		if route.DeletionRequestID != "" {
			return empty, false
		}
		b.Generation, b.Manager, b.Allocation, b.Runtime = route.Generation, route.ManagerID, route.AllocationID, route.RemoteSessionID
	}
	return b, true
}

func (wc *WorkerControlController) deliveryCurrent(ctx context.Context, d *entities.Delivery) bool {
	b := d.Binding
	a := slackAssignmentRequest{SlackBotID: b.BotID, WorkspaceID: b.Workspace, MemberID: b.Member, Channel: b.Channel, ThreadTS: b.Thread}
	switch d.Destination {
	case entities.DeliveryDestinationAgent:
		var p entities.AgentDeliveryPayload
		if json.Unmarshal(d.Payload, &p) != nil || p.SessionID != d.SessionID || len(p.Assignment) != 5 || p.Assignment["slackbot_id"] != b.BotID || p.Assignment["workspace_id"] != b.Workspace || p.Assignment["channel"] != b.Channel || p.Assignment["thread_ts"] != b.Thread || p.Assignment["member_id"] != b.Member {
			return false
		}
	case entities.DeliveryDestinationSlack:
		var p entities.SlackDeliveryPayload
		if json.Unmarshal(d.Payload, &p) != nil || p.SessionID != d.SessionID || p.SlackBotID != b.BotID || p.Channel != b.Channel || p.ThreadTS != b.Thread {
			return false
		}
	default:
		return false
	}
	expected, ok := wc.resolveDelivery(ctx, d.SessionID, d.Destination, a, b.ReplyMember, d.Payload)
	expected.Key, expected.Trace = d.IdempotencyKey, d.TraceID
	return ok && expected == b
}

func (wc *WorkerControlController) enqueueBound(c echo.Context, req enqueueDeliveryRequest, dest entities.DeliveryDestination, payload []byte) error {
	ctx, id := c.Request().Context(), c.Param("sessionId")
	b, ok := wc.resolveDelivery(ctx, id, dest, req.assignment(), req.ReplyMemberID, payload)
	if !ok {
		return echo.ErrForbidden
	}
	d := &entities.Delivery{SessionID: id, TraceID: req.TraceID, IdempotencyKey: string(dest) + ":" + req.IdempotencyKey, Destination: dest, Payload: payload, Binding: b}
	if strings.TrimSpace(d.TraceID) == "" {
		d.TraceID = d.IdempotencyKey
	}
	d.Binding.Key, d.Binding.Trace = d.IdempotencyKey, d.TraceID
	ctx = da.Bind[da.Enqueue](ctx, da.EnqueueTarget(d), wc.deliveryCurrent)
	stored, _, err := wc.deliveries.Enqueue(ctx, d)
	if err != nil {
		if err == repositories.ErrDeliveryConflict {
			return echo.ErrConflict
		}
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusAccepted, observeDelivery(stored))
}

func observeDelivery(d *entities.Delivery) deliveryObservation {
	return deliveryObservation{ID: d.ID, TraceID: d.TraceID, SessionID: d.SessionID, Destination: d.Destination, Status: d.Status, Attempts: d.Attempts, AvailableAt: d.AvailableAt, LeaseGeneration: d.LeaseGeneration, LeaseExpiresAt: d.LeaseExpiresAt, LastError: d.LastError, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
}

type deliveryLease struct {
	Owner      string `json:"owner"`
	Generation int64  `json:"generation"`
	Proof      string `json:"lease_proof"`
	Error      string `json:"error"`
	DelayMS    int64  `json:"delay_ms"`
}

func (r deliveryLease) target(c echo.Context) da.Target {
	return da.Target{ID: c.Param("deliveryId"), Owner: r.Owner, Generation: r.Generation, Proof: r.Proof}
}
func (r deliveryLease) reason() string {
	if r.Error == "default Slack credential is unavailable" {
		return r.Error
	}
	return "delivery unsuccessful"
}
func (wc *WorkerControlController) SlackDispatchDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return echo.ErrServiceUnavailable
	}
	var req deliveryLease
	if c.Bind(&req) != nil {
		return echo.ErrBadRequest
	}
	ctx := da.Bind[da.Dispatch](c.Request().Context(), req.target(c), wc.deliveryCurrent)
	d, err := wc.deliveries.Dispatch(ctx, c.Param("deliveryId"), time.Now().UTC())
	if err != nil {
		return echo.ErrConflict
	}
	return c.JSON(http.StatusOK, entities.Delivery{ID: d.ID, SessionID: d.SessionID, Destination: d.Destination, Payload: d.Payload, LeaseGeneration: d.LeaseGeneration, Attempts: d.Attempts})
}
