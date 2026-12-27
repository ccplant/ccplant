package controllers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

type acpIndexParams struct {
	sessionListParams
	Meta struct {
		JetBrains struct {
			AIR struct {
				Capabilities []string `json:"capabilities"`
				List         *struct {
					Limit            *int    `json:"limit"`
					Archived         *string `json:"archived"`
					IncludeWorktrees bool    `json:"includeWorktrees"`
				} `json:"list"`
			} `json:"air"`
		} `json:"jetbrains"`
	} `json:"_meta"`
}

type acpIndexRow struct {
	ID        string         `json:"sessionId"`
	Cwd       string         `json:"cwd"`
	Title     string         `json:"title"`
	UpdatedAt time.Time      `json:"updatedAt"`
	Meta      map[string]any `json:"_meta"`
}

type acpIndexEntry struct {
	id, cwd, owner, scope, team, agent, description string
	hidden                                          bool
	updatedAt                                       time.Time
	annotations                                     entities.SessionAnnotations
	route                                           *portrepos.SessionRoute
}

func acpIndexMeta(air map[string]any) map[string]any {
	return map[string]any{"jetbrains": map[string]any{"air": air}}
}

func (e acpIndexEntry) row() acpIndexRow {
	return acpIndexRow{ID: e.id, Cwd: e.cwd, Title: cmp.Or(e.annotations.Description, e.description),
		UpdatedAt: e.updatedAt.UTC(), Meta: acpIndexMeta(map[string]any{"version": 1, "archived": e.annotations.ACPArchived})}
}

func (e acpIndexEntry) readable(a *auth.AuthorizationContext) bool {
	if e.hidden || (e.route != nil && (e.route.Status == "templated" || e.route.DeletionRequestID != "")) {
		return false
	}
	return a != nil && a.PersonalScope.CanRead && e.agent != "pi" && e.agent != "pi-acp" &&
		(!a.IsServiceAccount() || (e.scope == string(entities.ScopeTeam) && e.team == a.ServiceAccountTeamID())) &&
		a.CanAccessResource(e.owner, e.scope, e.team) &&
		(e.scope != string(entities.ScopeTeam) || a.CanReadInTeam(e.team))
}

func acpLocalIndexEntry(s entities.Session) acpIndexEntry {
	agent := ""
	if typed, ok := s.(interface{ AgentType() string }); ok {
		agent = typed.AgentType()
	} else if provider, ok := s.(interface {
		Request() *entities.RunServerRequest
	}); ok {
		if req := provider.Request(); req != nil {
			agent = req.AgentType
		}
	}
	return acpIndexEntry{id: s.ID(), cwd: s.Tags()["cwd"], owner: s.UserID(), scope: string(s.Scope()), team: s.TeamID(),
		agent: agent, hidden: s.Tags()["hidden"] == "true", description: s.Description(), updatedAt: s.UpdatedAt(), annotations: getSessionAnnotations(s)}
}

func acpRoutedIndexEntry(r *portrepos.SessionRoute) acpIndexEntry {
	return acpIndexEntry{id: r.SessionID, cwd: r.Tags["cwd"], owner: r.UserID, scope: r.Scope, team: r.TeamID,
		agent: r.AgentType, hidden: r.Tags["hidden"] == "true", description: r.InitialMessage, updatedAt: cmp.Or(r.StatusUpdatedAt, r.StartedAt),
		annotations: r.Annotations, route: r}
}

func (c *ACPController) acpIndexEntry(ctx context.Context, id string) (acpIndexEntry, error) {
	if c.sessionRouteRepo != nil {
		getRoute := c.sessionRouteRepo.Get
		if fresh, ok := c.sessionRouteRepo.(interface {
			GetFresh(context.Context, string) (*portrepos.SessionRoute, error)
		}); ok {
			getRoute = fresh.GetFresh
		}
		r, err := getRoute(ctx, id)
		if err != nil {
			return acpIndexEntry{}, err
		}
		if r != nil {
			return acpRoutedIndexEntry(r), nil
		}
	}
	manager := c.sessionManagerProvider.GetSessionManager()
	var s entities.Session
	if getter, ok := manager.(interface {
		GetSessionContext(context.Context, string) (entities.Session, error)
	}); ok {
		var err error
		s, err = getter.GetSessionContext(ctx, id)
		if err != nil {
			return acpIndexEntry{}, err
		}
	} else {
		s = manager.GetSession(id)
	}
	if s != nil {
		return acpLocalIndexEntry(s), nil
	}
	return acpIndexEntry{}, nil
}

type acpIndexScope struct {
	User, Scope, Team, Cwd, Archived string
}

func newACPIndexScope(a *auth.AuthorizationContext, cwd, archived string) acpIndexScope {
	scope, team := a.ResolveScope(string(entities.ScopeUser), "")
	return acpIndexScope{User: a.PersonalScope.UserID, Scope: scope, Team: team, Cwd: cwd, Archived: archived}
}

func (s acpIndexScope) matches(e acpIndexEntry) bool {
	if s.Scope == string(entities.ScopeTeam) {
		if e.scope != s.Scope || e.team != s.Team {
			return false
		}
	} else if e.owner != s.User || (e.scope != s.Scope && e.scope != "") {
		return false
	}
	return (s.Cwd == "" || (e.cwd != "" && path.Clean(e.cwd) == s.Cwd)) &&
		(s.Archived == "all" || e.annotations.ACPArchived == (s.Archived == "archived"))
}

func (c *ACPController) acpIndexInventory(ctx context.Context, a *auth.AuthorizationContext, scope acpIndexScope) ([]acpIndexRow, error) {
	filter := entities.SessionFilter{UserID: scope.User}
	if scope.Team != "" {
		filter = entities.SessionFilter{Scope: entities.ScopeTeam, TeamID: scope.Team}
	}
	manager := c.sessionManagerProvider.GetSessionManager()
	var local []entities.Session
	if lister, ok := manager.(portrepos.SessionContextLister); ok {
		var err error
		local, err = lister.ListSessionsContext(ctx, filter)
		if err != nil {
			return nil, err
		}
	} else {
		local = manager.ListSessions(filter)
	}
	entries := make(map[string]acpIndexEntry, len(local))
	for _, s := range local {
		entries[s.ID()] = acpLocalIndexEntry(s)
	}
	if c.sessionRouteRepo != nil {
		var routes []*portrepos.SessionRoute
		var err error
		if repo, ok := c.sessionRouteRepo.(portrepos.FilteredSessionRouteRepository); ok {
			routes, err = repo.ListFiltered(ctx, portrepos.SessionRouteFilter{UserID: filter.UserID, Scope: string(filter.Scope), TeamID: filter.TeamID})
		} else {
			routes, err = c.sessionRouteRepo.List(ctx, filter.UserID)
		}
		if err != nil {
			return nil, err
		}
		for _, r := range routes {
			if r.RemoteSessionID != r.SessionID {
				delete(entries, r.RemoteSessionID)
			}
		}
		for _, r := range routes {
			entries[r.SessionID] = acpRoutedIndexEntry(r)
		}
	}
	rows := make([]acpIndexRow, 0, len(entries))
	for _, entry := range entries {
		if entry.readable(a) && scope.matches(entry) {
			rows = append(rows, entry.row())
		}
	}
	return rows, nil
}

type acpIndexCursor struct {
	Scope acpIndexScope
	Time  time.Time
	ID    string
}

func compareACPIndexPosition(aTime time.Time, aID string, bTime time.Time, bID string) int {
	return cmp.Or(bTime.Compare(aTime), strings.Compare(aID, bID))
}

func (c *ACPController) handleIndexList(ctx echo.Context, req acpRequest, params acpIndexParams) error {
	options := params.Meta.JetBrains.AIR.List
	archived := "unarchived"
	if options.Archived != nil {
		archived = *options.Archived
	}
	if archived != "all" && archived != "archived" && archived != "unarchived" || options.IncludeWorktrees {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "unsupported session index filter"))
	}
	limit := 50
	if options.Limit != nil {
		limit = min(*options.Limit, 100)
	}
	if limit < 1 {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid session index limit"))
	}
	a := auth.GetAuthorizationContext(ctx)
	if a == nil || a.PersonalScope.UserID == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}
	cwd := params.Cwd
	if cwd != "" {
		cwd = path.Clean(cwd)
	}
	scope := newACPIndexScope(a, cwd, archived)
	var cursor acpIndexCursor
	if params.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(params.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Scope != scope || cursor.ID == "" {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid session index cursor"))
		}
	}
	rows, err := c.acpIndexInventory(ctx.Request().Context(), a, scope)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index unavailable"))
	}
	slices.SortFunc(rows, func(a, b acpIndexRow) int {
		return compareACPIndexPosition(a.UpdatedAt, a.ID, b.UpdatedAt, b.ID)
	})
	if cursor.ID != "" {
		offset, _ := slices.BinarySearchFunc(rows, cursor, func(row acpIndexRow, cursor acpIndexCursor) int {
			return compareACPIndexPosition(row.UpdatedAt, row.ID, cursor.Time, cursor.ID)
		})
		if offset < len(rows) && compareACPIndexPosition(rows[offset].UpdatedAt, rows[offset].ID, cursor.Time, cursor.ID) == 0 {
			offset++
		}
		rows = rows[offset:]
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		raw, err := json.Marshal(acpIndexCursor{Scope: scope, Time: last.UpdatedAt, ID: last.ID})
		if err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index cursor unavailable"))
		}
		token := base64.RawURLEncoding.EncodeToString(raw)
		next = &token
	}
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, map[string]any{"sessions": rows, "nextCursor": next}))
}

func (c *ACPController) handleIndexBatchGet(ctx echo.Context, req acpRequest) error {
	var params struct {
		IDs  []string       `json:"sessionIds"`
		Meta map[string]any `json:"_meta"`
	}
	decoder := json.NewDecoder(bytes.NewReader(req.Params))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&params) != nil || params.IDs == nil || len(params.IDs) > 100 {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionIds must contain at most 100 distinct IDs"))
	}
	seen := make(map[string]bool, len(params.IDs))
	for _, id := range params.IDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionIds must contain distinct non-blank IDs"))
		}
		seen[id] = true
	}
	rows := make([]acpIndexRow, 0, len(params.IDs))
	a := auth.GetAuthorizationContext(ctx)
	for _, id := range params.IDs {
		entry, err := c.acpIndexEntry(ctx.Request().Context(), id)
		if err != nil {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index unavailable"))
		}
		if entry.id == id && entry.readable(a) {
			rows = append(rows, entry.row())
		}
	}
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, map[string]any{"sessions": rows}))
}

func (c *ACPController) handleIndexMutation(ctx echo.Context, req acpRequest) error {
	var params struct {
		ID    string `json:"sessionId"`
		Title string `json:"title"`
	}
	if json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.ID) == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "sessionId is required"))
	}
	var patch entities.UpdateSessionAnnotationsRequest
	if req.Method == "_session/rename" {
		title := []rune(strings.Join(strings.Fields(params.Title), " "))
		if len(title) == 0 || len(title) > 256 {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "title must contain 1 to 256 characters"))
		}
		normalized := string(title)
		patch.Description = &normalized
	} else {
		archived := req.Method == "_session/archive"
		patch.ACPArchived = &archived
	}
	a := auth.GetAuthorizationContext(ctx)
	for range 3 {
		entry, err := c.acpIndexEntry(ctx.Request().Context(), params.ID)
		if err != nil {
			break
		}
		if entry.id != params.ID || !entry.readable(a) {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32002, "session not found"))
		}
		if !a.PersonalScope.CanUpdate || (entry.scope == string(entities.ScopeTeam) && !a.CanUpdateInTeam(entry.team)) {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
		}
		err = c.updateACPIndexEntry(ctx.Request().Context(), entry, patch)
		if err == nil {
			return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
		}
		if !apierrors.IsConflict(err) {
			break
		}
	}
	return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index update failed"))
}

func (c *ACPController) updateACPIndexEntry(ctx context.Context, entry acpIndexEntry, patch entities.UpdateSessionAnnotationsRequest) error {
	if entry.route != nil {
		route := *entry.route
		if patch.Description != nil {
			route.Annotations.Description = *patch.Description
		}
		if patch.ACPArchived != nil {
			route.Annotations.ACPArchived = *patch.ACPArchived
		}
		if route.Annotations == entry.annotations {
			return nil
		}
		return c.sessionRouteRepo.Save(ctx, &route)
	}
	updater, ok := c.sessionManagerProvider.GetSessionManager().(sessionAnnotationUpdater)
	if !ok {
		return fmt.Errorf("session annotations are unavailable")
	}
	_, err := updater.UpdateSessionAnnotations(ctx, entry.id, patch)
	return err
}
