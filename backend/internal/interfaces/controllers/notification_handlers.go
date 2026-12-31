package controllers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/notification"
)

// NotificationHandlers handles notification-related HTTP requests
// This is a simpler handler that uses the notification.Service directly
type NotificationHandlers struct {
	service        *notification.Service
	sessionManager portrepos.SessionManager
	sessionRoutes  portrepos.SessionRouteRepository
}

// NewNotificationHandlers creates new notification handlers
func NewNotificationHandlers(service *notification.Service, sessionManager portrepos.SessionManager, sessionRoutes ...portrepos.SessionRouteRepository) *NotificationHandlers {
	var routeRepo portrepos.SessionRouteRepository
	if len(sessionRoutes) > 0 {
		routeRepo = sessionRoutes[0]
	}
	return &NotificationHandlers{
		service:        service,
		sessionManager: sessionManager,
		sessionRoutes:  routeRepo,
	}
}

type contextSessionGetter interface {
	GetSessionContext(context.Context, string) (entities.Session, error)
}

type notificationSession struct {
	StartedAt                                      time.Time
	Routed                                         bool
	AllocationID, ManagerID, RemoteSessionID, Pool string
	Generation                                     int64
	ID                                             string
	UserID                                         string
	Scope                                          entities.ResourceScope
	TeamID                                         string
	InitialMessage                                 string
}

func (h *NotificationHandlers) resolveNotificationSession(ctx context.Context, id string) (*notificationSession, error) {
	return h.resolveNotificationTarget(ctx, id, nil)
}

func (h *NotificationHandlers) resolveNotificationSendSession(ctx context.Context, id string) (*notificationSession, error) {
	if grant, ok := auth.AuthorizeNotificationRoute(ctx, id); ok {
		return h.resolveNotificationTarget(ctx, id, &grant)
	}
	return h.resolveNotificationSession(ctx, id)
}

func (h *NotificationHandlers) resolveNotificationTarget(ctx context.Context, id string, grant *auth.NotificationRouteGrant) (*notificationSession, error) {
	// Prefer durable routes even when the manager omits allocation and deletion metadata.
	if h.sessionRoutes != nil {
		get := h.sessionRoutes.Get
		if fresh, ok := h.sessionRoutes.(interface {
			GetFresh(context.Context, string) (*portrepos.SessionRoute, error)
		}); ok {
			get = fresh.GetFresh
		}
		route, err := get(ctx, id)
		if err == nil && route == nil && grant != nil {
			if reader, ok := h.sessionRoutes.(interface {
				NotificationRecipient(context.Context, string, auth.NotificationRouteGrant) (*portrepos.SessionRoute, error)
			}); ok {
				route, err = reader.NotificationRecipient(ctx, id, *grant)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("look up session route: %w", err)
		}
		if route != nil {
			if route.DeletionRequestID != "" || route.SessionID != id {
				return nil, nil
			}
			return &notificationSession{
				Routed: true, AllocationID: route.AllocationID, Generation: route.Generation,
				StartedAt: route.StartedAt.UTC(), ManagerID: route.ManagerID, RemoteSessionID: route.RemoteSessionID, Pool: route.Pool,
				ID: route.SessionID, UserID: route.UserID, Scope: entities.ResourceScope(route.Scope),
				TeamID: route.TeamID, InitialMessage: route.InitialMessage,
			}, nil
		}
	}
	var lookupErr error
	if getter, ok := h.sessionManager.(contextSessionGetter); ok {
		session, err := getter.GetSessionContext(ctx, id)
		if err != nil {
			lookupErr = err
		} else if session != nil {
			return notificationSessionFromEntity(session), nil
		}
	} else if h.sessionManager != nil {
		if session := h.sessionManager.GetSession(id); session != nil {
			return notificationSessionFromEntity(session), nil
		}
	}

	if lookupErr != nil {
		return nil, fmt.Errorf("look up session: %w", lookupErr)
	}
	return nil, nil
}

func notificationSessionFromEntity(session entities.Session) *notificationSession {
	return &notificationSession{
		StartedAt: session.StartedAt().UTC(), ID: session.ID(), UserID: session.UserID(), Scope: session.Scope(),
		TeamID: session.TeamID(), InitialMessage: session.Description(),
	}
}

// Subscribe handles POST /notification/subscribe
func (h *NotificationHandlers) Subscribe(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	var req notification.SubscribeRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	// Validate request
	if req.UserID != "" && req.UserID != string(user.ID()) || req.TeamID != "" {
		return echo.ErrForbidden
	}
	if req.Endpoint == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Endpoint is required")
	}
	if err := notification.ValidatePushEndpoint(req.Endpoint); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if req.Keys == nil || req.Keys["p256dh"] == "" || req.Keys["auth"] == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Keys with p256dh and auth are required")
	}

	// Extract device information from request
	deviceInfo := notification.ExtractDeviceInfo(c.Request())

	// Create subscription
	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationSubscribe](ctx, string(user.ID()), req.Endpoint)
	if !ok {
		return echo.ErrForbidden
	}
	sub, err := h.service.Subscribe(ctx, grant, user, req.Endpoint, req.Keys, deviceInfo)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to create subscription")
	}

	return c.JSON(http.StatusOK, notification.SubscribeResponse{
		Success:        true,
		SubscriptionID: sub.ID,
	})
}

// GetSubscriptions handles GET /notification/subscribe
func (h *NotificationHandlers) GetSubscriptions(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationListSubscriptions](ctx, string(user.ID()), "")
	if !ok {
		return echo.ErrForbidden
	}
	subscriptions, err := h.service.GetSubscriptions(ctx, grant, string(user.ID()))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get subscriptions")
	}

	return c.JSON(http.StatusOK, subscriptions)
}

// DeleteSubscription handles DELETE /notification/subscribe
func (h *NotificationHandlers) DeleteSubscription(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	var req notification.DeleteSubscriptionRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	if req.UserID != "" && req.UserID != string(user.ID()) || req.TeamID != "" {
		return echo.ErrForbidden
	}
	if req.Endpoint == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Endpoint is required")
	}

	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationUnsubscribe](ctx, string(user.ID()), req.Endpoint)
	if !ok {
		return echo.ErrForbidden
	}
	err := h.service.DeleteSubscription(ctx, grant, string(user.ID()), req.Endpoint, req.SubscriptionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "Subscription not found")
	}

	return c.JSON(http.StatusOK, map[string]bool{
		"success": true,
	})
}

// Webhook handles POST /notifications/webhook
func (h *NotificationHandlers) Webhook(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	var webhook notification.WebhookRequest
	if err := c.Bind(&webhook); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid webhook payload")
	}

	// Validate webhook
	if webhook.SessionID == "" || webhook.EventType == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "SessionID and EventType are required")
	}
	if h.sessionManager == nil && h.sessionRoutes == nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Session manager not available")
	}
	session, err := h.resolveNotificationSession(c.Request().Context(), webhook.SessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "Session lookup is temporarily unavailable").SetInternal(err)
	}
	if session == nil || session.ID != webhook.SessionID || !canAccessNotificationSession(c, session) {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}

	// Resolve the recipient before inspecting any subscriptions.
	if webhook.UserID != "" && webhook.UserID != session.UserID {
		return echo.ErrForbidden
	}
	if session.Scope == entities.ScopeTeam {
		return c.JSON(http.StatusOK, map[string]bool{"success": true})
	}
	webhook.UserID = session.UserID
	status, _ := webhook.Data["status"].(string)
	webhook.Data = map[string]any{"session_id": session.ID, "initial_message": session.InitialMessage, "status": status}
	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationWebhook](ctx, session.UserID, session.ID)
	if !ok {
		return echo.ErrForbidden
	}
	if err := h.service.ProcessWebhook(ctx, grant, webhook, h.sameSession(ctx, *session)); err != nil {
		return echo.ErrServiceUnavailable
	}
	return c.JSON(http.StatusOK, map[string]bool{
		"success": true,
	})
}

// SendNotification handles POST /notifications/send
//
// Routing logic:
//   - session_id provided: look up the session via SessionManager.
//   - team-scoped session → no notification is sent (return success).
//   - user-scoped session → resolve to the session owner's user_id and send.
//   - user_id provided: send directly to that user.
func (h *NotificationHandlers) SendNotification(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	var req notification.SendNotificationRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}

	if req.Title == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Title is required")
	}
	if req.Body == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Body is required")
	}
	if req.SessionID == "" && req.UserID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Either session_id or user_id is required")
	}

	// When session_id is provided, resolve the target user from the session.
	var current func() bool
	if req.SessionID != "" {
		if h.sessionManager == nil && h.sessionRoutes == nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Session manager not available")
		}

		session, err := h.resolveNotificationSendSession(c.Request().Context(), req.SessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Session lookup is temporarily unavailable")
		}
		if session == nil {
			return echo.NewHTTPError(http.StatusNotFound, "session not found")
		}
		if session.ID != req.SessionID || !canAccessNotificationSession(c, session) {
			return echo.NewHTTPError(http.StatusNotFound, "session not found")
		}

		// Team-scoped sessions do not trigger push notifications.
		if session.Scope == entities.ScopeTeam {
			return c.JSON(http.StatusOK, &notification.SendNotificationResponse{
				Success: true,
				Message: "team-scoped sessions do not trigger push notifications",
			})
		}

		// User-scoped session: resolve to the owner's user_id.
		if req.UserID != "" && req.UserID != session.UserID {
			return echo.ErrForbidden
		}
		req.UserID = session.UserID
		ctx := c.Request().Context()
		want := *session
		current = func() bool {
			got, err := h.resolveNotificationSendSession(ctx, want.ID)
			return err == nil && got != nil && *got == want
		}

		// Auto-construct session URL from NOTIFICATION_BASE_URL if not provided.
		if req.URL == "" {
			if baseURL := os.Getenv("NOTIFICATION_BASE_URL"); baseURL != "" {
				req.URL = baseURL + "/sessions/" + session.ID
			}
		}

		// Add session description (initial message) so the recipient knows which task triggered this.
		if req.InitialMessage == "" {
			if desc := session.InitialMessage; desc != "" {
				req.InitialMessage = desc
			}
		}

	} else if !user.IsAdmin() && !user.OwnsResource(entities.UserID(req.UserID)) {
		return echo.NewHTTPError(http.StatusForbidden, "cannot notify another user")
	}

	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationSend](ctx, req.UserID, req.SessionID)
	if !ok {
		return echo.ErrForbidden
	}
	resp, err := h.service.SendNotification(ctx, grant, req, current)
	if err != nil {
		// Only expose fixed stages. Provider and storage errors can contain private data.
		message := "Notification destination lookup failed"
		switch {
		case errors.Is(err, notification.ErrHistoryWrite):
			message = "Notification history write failed"
		case errors.Is(err, notification.ErrDelivery):
			message = "Notification delivery failed"
		case errors.Is(err, notification.ErrStale):
			message = "Notification target revalidation failed"
		}
		return echo.NewHTTPError(http.StatusInternalServerError, message)
	}

	return c.JSON(http.StatusOK, resp)
}

func canAccessNotificationSession(ctx echo.Context, session *notificationSession) bool {
	if session.Scope == entities.ScopeTeam {
		authzCtx := auth.GetAuthorizationContext(ctx)
		return authzCtx != nil && authzCtx.CanAccessTeam(session.TeamID)
	}
	return (session.Scope == entities.ScopeUser || session.Scope == "") && session.TeamID == "" && session.UserID != "" && auth.UserOwnsSession(ctx, session.UserID)
}

// GetHistory handles GET /notifications/history
func (h *NotificationHandlers) GetHistory(c echo.Context) error {
	user := auth.GetUserFromContext(c)
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	// Parse query parameters
	limit := 50
	offset := 0

	if limitStr := c.QueryParam("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 100 {
			limit = l
		}
	}

	if offsetStr := c.QueryParam("offset"); offsetStr != "" {
		if o, err := strconv.Atoi(offsetStr); err == nil && o >= 0 {
			offset = o
		}
	}

	// Build filters
	filters := make(map[string]string)
	if sessionID := c.QueryParam("session_id"); sessionID != "" {
		filters["session_id"] = sessionID
	}
	if notificationType := c.QueryParam("type"); notificationType != "" {
		filters["type"] = notificationType
	}

	// Get history
	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationHistory](ctx, string(user.ID()), "")
	if !ok {
		return echo.ErrForbidden
	}
	history, err := h.service.GetNotificationHistory(ctx, grant, string(user.ID()), limit, offset, filters)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get notification history")
	}

	return c.JSON(http.StatusOK, history)
}

func (h *NotificationHandlers) sameSession(ctx context.Context, want notificationSession) func() bool {
	return func() bool {
		got, err := h.resolveNotificationSession(ctx, want.ID)
		return err == nil && got != nil && *got == want
	}
}
func (h *NotificationHandlers) MarkRead(c echo.Context) error {
	actor, ok := auth.AuthenticatedPrincipalFromContext(c.Request().Context())
	if !ok {
		return echo.ErrUnauthorized
	}
	if c.QueryParam("user_id") != "" || c.QueryParam("team_id") != "" {
		return echo.ErrForbidden
	}
	owner, id := actor.StorageIdentity().UserID, c.Param("id")
	ctx := c.Request().Context()
	grant, ok := auth.AuthorizeNotification[auth.NotificationMarkRead](ctx, owner, id)
	if !ok {
		return echo.ErrForbidden
	}

	if id == "" || h.service.MarkRead(ctx, grant, owner, id) != nil {
		return echo.ErrNotFound
	}
	return c.NoContent(http.StatusNoContent)
}
