package controllers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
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
	if !slackDeliveryWorker(c) {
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
	return wc.queueDelivery(c, req, &entities.Delivery{TraceID: req.TraceID, SessionID: c.Param("sessionId"), IdempotencyKey: "agent:" + req.IdempotencyKey, Destination: entities.DeliveryDestinationAgent, Payload: payload})
}

func (wc *WorkerControlController) SlackEnqueueSlackDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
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
	return wc.queueDelivery(c, req, &entities.Delivery{TraceID: req.TraceID, SessionID: c.Param("sessionId"), IdempotencyKey: "slack:" + req.IdempotencyKey, Destination: entities.DeliveryDestinationSlack, Payload: payload})
}

func (wc *WorkerControlController) SlackClaimDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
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
	deadline := time.Now().Add(20 * time.Second)
	for {
		now := time.Now().UTC()
		ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.ClaimDelivery, wc.currentDelivery, req.Owner, req.Destinations, now, 3*time.Minute)
		delivery, err := wc.deliveries.ClaimNext(ctx, req.Owner, req.Destinations, now, 3*time.Minute)
		if err != nil {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		if delivery != nil {
			return c.JSON(http.StatusOK, delivery)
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
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		Owner      string `json:"owner"`
		Generation int64  `json:"generation"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery completion")
	}
	now := time.Now().UTC()
	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.CompleteDelivery, wc.currentDelivery, c.Param("deliveryId"), req.Owner, req.Generation, now)
	if err := wc.deliveries.Complete(ctx, c.Param("deliveryId"), req.Owner, req.Generation, now); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackRetryDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		Owner      string `json:"owner"`
		Generation int64  `json:"generation"`
		Error      string `json:"error"`
		DelayMS    int64  `json:"delay_ms"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery retry")
	}
	now := time.Now().UTC()
	available := now.Add(time.Duration(req.DelayMS) * time.Millisecond)
	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.RetryDelivery, wc.currentDelivery, c.Param("deliveryId"), req.Owner, req.Generation, req.Error, available, now)
	if err := wc.deliveries.Retry(ctx, c.Param("deliveryId"), req.Owner, req.Generation, req.Error, available, now); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackFailDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	var req struct {
		Owner      string `json:"owner"`
		Generation int64  `json:"generation"`
		Error      string `json:"error"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid delivery failure")
	}
	now := time.Now().UTC()
	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.FailDelivery, wc.currentDelivery, c.Param("deliveryId"), req.Owner, req.Generation, req.Error, now)
	if err := wc.deliveries.Fail(ctx, c.Param("deliveryId"), req.Owner, req.Generation, req.Error, now); err != nil {
		if errors.Is(err, repositories.ErrDeliveryConflict) {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (wc *WorkerControlController) SlackGetDelivery(c echo.Context) error {
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}

	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.ReadDelivery, wc.currentDelivery, c.Param("deliveryId"))
	delivery, err := wc.deliveries.Get(ctx, c.Param("deliveryId"))
	if err != nil {
		return err
	}
	if delivery == nil {
		return c.NoContent(http.StatusNotFound)
	}
	return c.JSON(http.StatusOK, deliveryObservation{ID: delivery.ID, Status: delivery.Status})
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
	if !slackDeliveryWorker(c) {
		return echo.ErrUnauthorized
	}
	if wc.deliveries == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	traceID := strings.TrimSpace(c.QueryParam("trace_id"))
	if traceID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "trace_id is required")
	}

	ctx := repositories.AuthorizeDelivery(c.Request().Context(), repositories.TraceDelivery, wc.currentDelivery, traceID)
	trace, err := wc.deliveries.Trace(ctx, traceID)
	if err != nil {
		return err
	}
	observations := make([]deliveryObservation, 0, len(trace.Deliveries))
	for _, delivery := range trace.Deliveries {
		observations = append(observations, deliveryObservation{
			ID: delivery.ID, TraceID: delivery.TraceID, SessionID: delivery.SessionID,
			Destination: delivery.Destination, Status: delivery.Status, Attempts: delivery.Attempts,
			AvailableAt: delivery.AvailableAt, LeaseGeneration: delivery.LeaseGeneration,
			LeaseExpiresAt: delivery.LeaseExpiresAt, LastError: delivery.LastError,
			CreatedAt: delivery.CreatedAt, UpdatedAt: delivery.UpdatedAt,
		})
	}
	return c.JSON(http.StatusOK, map[string]any{
		"trace_id": traceID, "deliveries": observations, "events": trace.Events,
		"journal_event_count": trace.JournalEventCount, "projected_event_count": trace.ProjectedEventCount,
		"event_projection_complete": trace.ProjectionComplete,
	})
}
