package controllers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	da "github.com/takutakahashi/agentapi-proxy/internal/deliveryauth"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type enqueueDeliveryRequest struct {
	IdempotencyKey string `json:"idempotency_key"`
	TraceID        string `json:"trace_id"`
	Message        string `json:"message"`
	Cursor         string `json:"cursor,omitempty"`
	StopFirst      bool   `json:"stop_first,omitempty"`
	SlackBotID     string `json:"slackbot_id"`
	Channel        string `json:"channel"`
	ThreadTS       string `json:"thread_ts"`
	WorkspaceID    string `json:"workspace_id"`
	MemberID       string `json:"member_id"`
	ReplyMemberID  string `json:"reply_member_id,omitempty"`
}

func (r enqueueDeliveryRequest) assignment() slackAssignmentRequest {
	return slackAssignmentRequest{SlackBotID: r.SlackBotID, Channel: r.Channel, ThreadTS: r.ThreadTS, WorkspaceID: r.WorkspaceID, MemberID: r.MemberID}
}

func (wc *WorkerControlController) SlackEnqueueAgentDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req enqueueDeliveryRequest
	if err := c.Bind(&req); err != nil || strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.IdempotencyKey) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "message and idempotency_key are required")
	}
	payload, err := json.Marshal(entities.AgentDeliveryPayload{SessionID: c.Param("sessionId"), Message: req.Message, StopFirst: req.StopFirst,
		Assignment: map[string]string{"slackbot_id": req.SlackBotID, "channel": req.Channel, "thread_ts": req.ThreadTS, "workspace_id": req.WorkspaceID, "member_id": req.MemberID}})
	if err != nil {
		return err
	}
	return wc.enqueueBound(c, req, entities.DeliveryDestinationAgent, payload)
}

func (wc *WorkerControlController) SlackEnqueueSlackDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req enqueueDeliveryRequest
	if err := c.Bind(&req); err != nil || strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.IdempotencyKey) == "" || strings.TrimSpace(req.Cursor) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "message, cursor, and idempotency_key are required")
	}
	payload, err := json.Marshal(entities.SlackDeliveryPayload{SessionID: c.Param("sessionId"), SlackBotID: req.SlackBotID, Channel: req.Channel, ThreadTS: req.ThreadTS, Cursor: req.Cursor, Message: req.Message})
	if err != nil {
		return err
	}
	return wc.enqueueBound(c, req, entities.DeliveryDestinationSlack, payload)
}

func (wc *WorkerControlController) SlackClaimDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		Owner        string                         `json:"owner"`
		Destinations []entities.DeliveryDestination `json:"destinations"`
	}
	if err := c.Bind(&req); err != nil || strings.TrimSpace(req.Owner) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "owner is required")
	}
	ctx := da.Bind[da.Claim](c.Request().Context(), da.ClaimTarget(req.Owner, req.Destinations), wc.deliveryCurrent)
	deadline := time.Now().Add(20 * time.Second)
	for {
		delivery, err := wc.deliveries.ClaimNext(ctx, req.Owner, req.Destinations, time.Now().UTC(), 3*time.Minute)
		if err != nil {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		if delivery != nil {
			return c.JSON(http.StatusOK, map[string]any{
				"id": delivery.ID, "session_id": delivery.SessionID, "destination": delivery.Destination,
				"lease_owner": delivery.LeaseOwner, "lease_generation": delivery.LeaseGeneration,
				"lease_proof": delivery.LeaseProof, "lease_expires_at": delivery.LeaseExpiresAt,
				"attempts": delivery.Attempts, "binding": map[string]string{"bot_id": delivery.Binding.BotID},
			})
		}
		if time.Now().After(deadline) {
			return c.NoContent(http.StatusNoContent)
		}
		select {
		case <-c.Request().Context().Done():
			return nil
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (wc *WorkerControlController) SlackCompleteDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req deliveryLease
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery completion")
	}
	if err := wc.deliveries.Complete(da.Bind[da.Complete](c.Request().Context(), req.target(c), wc.deliveryCurrent), c.Param("deliveryId"), req.Owner, req.Generation, time.Now().UTC()); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackRetryDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req deliveryLease
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery retry")
	}
	if req.DelayMS < 0 || req.DelayMS > 3600000 {
		return echo.ErrBadRequest
	}
	now := time.Now().UTC()
	if err := wc.deliveries.Retry(da.Bind[da.Retry](c.Request().Context(), req.target(c), wc.deliveryCurrent), c.Param("deliveryId"), req.Owner, req.Generation, req.reason(), now.Add(time.Duration(req.DelayMS)*time.Millisecond), now); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackFailDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req deliveryLease
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery failure")
	}
	if err := wc.deliveries.Fail(da.Bind[da.Fail](c.Request().Context(), req.target(c), wc.deliveryCurrent), c.Param("deliveryId"), req.Owner, req.Generation, req.reason(), time.Now().UTC()); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackGetDelivery(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	delivery, err := wc.deliveries.Get(da.Bind[da.Read](c.Request().Context(), da.Target{ID: c.Param("deliveryId")}, wc.deliveryCurrent), c.Param("deliveryId"))
	if errors.Is(err, repositories.ErrDeliveryConflict) {
		return echo.ErrNotFound
	}
	if err != nil {
		return err
	}
	if delivery == nil {
		return c.NoContent(http.StatusNotFound)
	}
	return c.JSON(http.StatusOK, observeDelivery(delivery))
}

type deliveryObservation struct {
	ID              string                        `json:"id"`
	TraceID         string                        `json:"trace_id"`
	SessionID       string                        `json:"session_id"`
	Destination     entities.DeliveryDestination  `json:"destination"`
	Status          entities.OutboxDeliveryStatus `json:"status"`
	Attempts        int                           `json:"attempts"`
	AvailableAt     time.Time                     `json:"available_at"`
	LeaseGeneration int64                         `json:"lease_generation"`
	LeaseExpiresAt  time.Time                     `json:"lease_expires_at,omitempty"`
	LastError       string                        `json:"last_error,omitempty"`
	CreatedAt       time.Time                     `json:"created_at"`
	UpdatedAt       time.Time                     `json:"updated_at"`
}

// SlackGetDeliveryTrace exposes a credential-free observation projection for
// E2E and operations. Payloads and idempotency keys are intentionally omitted.
func (wc *WorkerControlController) SlackGetDeliveryTrace(c echo.Context) error {
	if !da.Slack(c.Request().Context()) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	traceID := strings.TrimSpace(c.QueryParam("trace_id"))
	if traceID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "trace_id is required")
	}
	trace, err := wc.deliveries.Trace(da.Bind[da.Trace](c.Request().Context(), da.Target{ID: traceID}, wc.deliveryCurrent), traceID)
	if err != nil {
		return err
	}
	observations := make([]deliveryObservation, 0, len(trace.Deliveries))
	for _, delivery := range trace.Deliveries {
		observations = append(observations, observeDelivery(delivery))
	}
	return c.JSON(http.StatusOK, map[string]any{
		"trace_id": traceID, "deliveries": observations, "events": trace.Events,
		"journal_event_count": trace.JournalEventCount, "projected_event_count": trace.ProjectedEventCount,
		"event_projection_complete": trace.ProjectionComplete,
	})
}
