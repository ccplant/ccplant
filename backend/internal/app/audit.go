package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/auditlog"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/executorproxy"
)

func auditIPExtractor(trustedCIDRs string) echo.IPExtractor {
	options := []echo.TrustOption{
		echo.TrustLoopback(false),
		echo.TrustLinkLocal(false),
		echo.TrustPrivateNet(false),
	}
	for _, raw := range strings.Split(trustedCIDRs, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		_, network, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err != nil {
			slog.Error("invalid AGENTAPI_AUDIT_TRUSTED_PROXY_CIDRS, using direct peer addresses")
			return echo.ExtractIPDirect()
		}
		options = append(options, echo.TrustIPRange(network))
	}
	return echo.ExtractIPFromXFFHeader(options...)
}

func (s *Server) setupAudit() {
	if s.kvStore == nil && s.persistenceClient == nil {
		return
	}
	store := auditlog.NewStore(s.GetApplicationKVStore(), s.namespace)
	if apiRequestAuditEnabled() {
		s.echo.Pre(auditAPIRequests(store, auditIPExtractor(os.Getenv("AGENTAPI_AUDIT_TRUSTED_PROXY_CIDRS"))))
	}
	s.echo.POST("/internal/session-runtime/:sessionId/executor-audit-events", s.receiveExecutorAudit(store))
	admin := auth.RequirePermission(entities.PermissionAdmin, s.container.AuthService)
	s.echo.GET("/admin/audit-events", func(c echo.Context) error {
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
		events, next, err := store.ListPage(c.Request().Context(), cursor, limit)
		if errors.Is(err, kvstore.ErrInvalidAuditCursor) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid or expired cursor")
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, struct {
			Events     []auditlog.Event `json:"events"`
			NextCursor string           `json:"next_cursor,omitempty"`
		}{Events: events, NextCursor: next})
	}, admin)
	s.echo.GET("/admin/audit-events/executor/:sessionId/:id", func(c echo.Context) error {
		event, err := store.GetExecutor(c.Request().Context(), c.Param("sessionId"), c.Param("id"))
		if errors.Is(err, kvstore.ErrNotFound) {
			return echo.ErrNotFound
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, event)
	}, admin)
	s.echo.GET("/admin/audit-events/:id", func(c echo.Context) error {
		event, err := store.Get(c.Request().Context(), c.Param("id"))
		if errors.Is(err, kvstore.ErrNotFound) {
			return echo.ErrNotFound
		}
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, event)
	}, admin)
	s.echo.GET("/admin/audit-events/executor/:sessionId", func(c echo.Context) error {
		id := c.Param("sessionId")
		if !auditlog.ValidID(id) {
			return echo.ErrBadRequest
		}
		events, err := store.ListExecutor(c.Request().Context(), id)
		if err != nil {
			return echo.ErrInternalServerError.WithInternal(err)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(http.StatusOK, events)
	}, admin)
}

func apiRequestAuditEnabled() bool {
	switch os.Getenv("AGENTAPI_API_AUDIT_DISABLED") {
	case "1":
		return false
	case "0":
		return true
	default:
		return !buildinfo.IsPreview()
	}
}

func auditAPIRequests(store *auditlog.Store, clientIP echo.IPExtractor) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			request := c.Request()
			event := auditlog.Event{
				ID: uuid.NewString(), Kind: "api", RecordedAt: time.Now().UTC(),
				API: &auditlog.APIRequest{Method: request.Method, IP: clientIP(request)},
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
				if user := auth.GetUserFromContext(c); user != nil {
					event.ActorID = string(user.ID())
				}
				ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 2*time.Second)
				defer cancel()
				if err := store.Append(ctx, event); err != nil {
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

func (s *Server) receiveExecutorAudit(store *auditlog.Store) echo.HandlerFunc {
	return func(c echo.Context) error {
		req := c.Request()
		sessionID := c.Param("sessionId")
		if !auditlog.ValidID(sessionID) {
			return echo.ErrBadRequest
		}
		var actor string
		if c.QueryParam("generation") != "" {
			route, status := controllers.AuthorizeSessionRuntimeCredential(c, s.sessionRouteRepo)
			if status != http.StatusOK {
				return c.NoContent(status)
			}
			actor = route.UserID
		} else {
			token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
			validator, supported := s.sessionManager.(interface{ ValidateSessionControlToken(string, string) bool })
			if !ok || !supported || !validator.ValidateSessionControlToken(sessionID, token) {
				return echo.ErrUnauthorized
			}
			session := s.sessionManager.GetSession(sessionID)
			if session == nil {
				return echo.ErrNotFound
			}
			actor = session.UserID()
		}
		var body executorproxy.AuditEvent
		decoder := json.NewDecoder(http.MaxBytesReader(c.Response(), req.Body, executorproxy.MaxAuditPayload))
		if err := decoder.Decode(&body); err != nil || !auditlog.ValidID(body.ID) ||
			body.StartedAt.IsZero() || body.Directory == "" || len(body.Args) == 0 {
			return echo.ErrBadRequest
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return echo.ErrBadRequest
		}
		event := auditlog.Event{
			ID: body.ID, Kind: "executor", RecordedAt: time.Now().UTC(),
			ActorID: actor, SessionID: sessionID, Executor: &body,
		}
		if err := store.Append(req.Context(), event); err != nil {
			return echo.ErrServiceUnavailable.WithInternal(err)
		}
		return c.NoContent(http.StatusNoContent)
	}
}
