package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	runnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

func (store *Store) Register(e *echo.Echo, routes repositories.SessionRouteRepository, manager repositories.SessionManager, runners ...runnercore.Store) {
	e.POST("/internal/session-runtime/:sessionId/executor-audit-events", store.receiveExecutorAudit(routes, manager, runners...))
	e.GET("/admin/audit-events/retention", store.getRetention)
	e.PUT("/admin/audit-events/retention", store.setRetention)
	e.GET("/admin/audit-events", func(c echo.Context) error {
		limit := 25
		if raw := c.QueryParam("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 50 {
				return echo.NewHTTPError(http.StatusBadRequest, "limit must be between 1 and 50")
			}
			limit = parsed
		}
		cursor := c.QueryParam("cursor")
		if len(cursor) > 2048 {
			return echo.ErrBadRequest
		}
		g, err := authorize(c.Request().Context(), store, page{cursor, limit})
		if err != nil {
			return err
		}
		events, next, err := store.listPage(c.Request().Context(), g)
		if errors.Is(err, kvstore.ErrInvalidAuditCursor) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid or expired cursor")
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, struct {
			Events     []Event `json:"events"`
			NextCursor string  `json:"next_cursor,omitempty"`
		}{Events: events, NextCursor: next})
	})
	e.GET("/admin/audit-events/executor/:sessionId/:id", func(c echo.Context) error {
		g, err := authorize(c.Request().Context(), store, executorDetail{c.Param("sessionId"), c.Param("id")})
		if err != nil {
			return err
		}
		event, err := store.getExecutor(c.Request().Context(), g)
		if errors.Is(err, kvstore.ErrNotFound) {
			return echo.ErrNotFound
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, event)
	})
	e.GET("/admin/audit-events/:id", func(c echo.Context) error {
		g, err := authorize(c.Request().Context(), store, apiDetail{c.Param("id")})
		if err != nil {
			return err
		}
		event, err := store.get(c.Request().Context(), g)
		if errors.Is(err, kvstore.ErrNotFound) {
			return echo.ErrNotFound
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, event)
	})
	e.GET("/admin/audit-events/executor/:sessionId", func(c echo.Context) error {
		id := c.Param("sessionId")
		if !ValidID(id) {
			return echo.ErrBadRequest
		}
		g, err := authorize(c.Request().Context(), store, sessionList{id})
		if err != nil {
			return err
		}
		events, err := store.listExecutor(c.Request().Context(), g)
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, events)
	})
}

func (store *Store) APIRequests(clientIP echo.IPExtractor) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			request := c.Request()
			event := Event{
				Scope: authzscope.ScopeSystem, ID: uuid.NewString(), Kind: "api", RecordedAt: time.Now().UTC(),
				API: &APIRequest{Method: request.Method, IP: clientIP(request)},
			}
			response := c.Response()
			response.Header().Set("X-Audit-Event-ID", event.ID)
			recorded := false
			record := func() {
				if recorded {
					return
				}
				recorded = true
				if response.Status == http.StatusNoContent && isInternalAuditPoll(request.Method, c.Path()) {
					response.Header().Del("X-Audit-Event-ID")
					return
				}
				event.API.Route = c.Path()
				event.API.Status = response.Status
				if actor, ok := auth.AuthenticatedPrincipalFromContext(c.Request().Context()); ok {
					event.ActorID = actor.StorageIdentity().ActorID
					event.Scope, event.Owner = "user", event.ActorID
					if team, ok := actor.AuditTeam(); ok {
						event.Scope, event.Owner = "team", team
					}
				}
				ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 2*time.Second)
				defer cancel()
				if err := store.appendEvent(ctx, request, appendGrant{request, store, event, func() bool {
					return c.Response() == response && response.Header().Get("X-Audit-Event-ID") == event.ID && event.API.Status == response.Status
				}}); err != nil {
					slog.Error("failed to persist API audit event", "event_id", event.ID, "error", err)
				}
			}
			// Capture status at the start of streaming responses as well.
			response.Before(record)
			if err := next(c); err != nil {
				c.Error(err)
			}
			record()
			return nil
		}
	}
}

func isInternalAuditPoll(method, route string) bool {
	switch route {
	case "/internal/session-control/:sessionId/commands",
		"/internal/external-session-manager/control/commands",
		"/internal/external-session-managers/:managerId/control/commands",
		"/internal/session-runtime/:sessionId/requests",
		"/internal/session-runners/allocations/next",
		"/internal/session-provisioners/:sessionId/provision-requests",
		"/internal/session-allocations/next":
		return method == http.MethodGet
	case "/internal/slack-worker/deliveries/claim":
		return method == http.MethodPost
	default:
		return false
	}
}

func (store *Store) receiveExecutorAudit(routes repositories.SessionRouteRepository, manager repositories.SessionManager, runners ...runnercore.Store) echo.HandlerFunc {
	var runnerStore runnercore.Store
	if len(runners) > 0 {
		runnerStore = runners[0]
	}
	return func(c echo.Context) error {
		req := c.Request()
		if _, worker := serviceauth.FromContext(req.Context()); worker {
			return echo.ErrForbidden
		}
		if len(req.Header.Values("Authorization")) != 1 {
			return echo.ErrUnauthorized
		}
		sessionID := c.Param("sessionId")
		if !ValidID(sessionID) {
			return echo.ErrBadRequest
		}
		resolve := func() (owner, int) {
			if c.QueryParam("generation") != "" {
				route, status := controllers.AuthorizeAssignedRuntime(c, routes, runnerStore)
				if status != http.StatusOK {
					return owner{}, status
				}
				if route.SessionID != sessionID || route.Generation <= 0 || route.DeletionRequestID != "" {
					return owner{}, http.StatusConflict
				}
				return owner{route.UserID, route.Scope, route.TeamID, route.Generation, route.ManagerID}, http.StatusOK
			}
			token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
			validator, supported := manager.(interface{ ValidateSessionControlToken(string, string) bool })
			if !ok || token == "" || !supported || !validator.ValidateSessionControlToken(sessionID, token) {
				return owner{}, http.StatusUnauthorized
			}
			session := manager.GetSession(sessionID)
			if session == nil || session.ID() != sessionID {
				return owner{}, http.StatusNotFound
			}
			return owner{actor: session.UserID(), scope: string(session.Scope()), team: session.TeamID()}, http.StatusOK
		}
		initial, status := resolve()
		if status != http.StatusOK {
			return c.NoContent(status)
		}
		target := initial.actor
		switch initial.scope {
		case "user":
			if initial.team != "" {
				return echo.ErrForbidden
			}
		case "team":
			target = initial.team
		default:
			return echo.ErrForbidden
		}
		if strings.TrimSpace(target) == "" {
			return echo.ErrForbidden
		}
		var body executorproxy.AuditEvent
		decoder := json.NewDecoder(http.MaxBytesReader(c.Response(), req.Body, executorproxy.MaxAuditPayload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil || !ValidID(body.ID) ||
			body.StartedAt.IsZero() || body.Directory == "" || len(body.Args) == 0 {
			return echo.ErrBadRequest
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return echo.ErrBadRequest
		}
		event := Event{
			ID: body.ID, Kind: "executor", RecordedAt: time.Now().UTC(),
			Scope: initial.scope, Owner: target, ActorID: initial.actor, SessionID: sessionID, Executor: &body,
		}
		if err := store.appendEvent(req.Context(), req, appendGrant{req, store, event, func() bool {
			current, status := resolve()
			return status == http.StatusOK && current == initial && c.Param("sessionId") == sessionID
		}}); err != nil {
			if errors.Is(err, kvstore.ErrAccessDenied) || errors.Is(err, kvstore.ErrConflict) {
				return echo.ErrConflict
			}
			return echo.ErrServiceUnavailable.WithInternal(err)
		}
		return c.NoContent(http.StatusNoContent)
	}
}

type owner struct {
	actor, scope, team string
	generation         int64
	manager            string
}
