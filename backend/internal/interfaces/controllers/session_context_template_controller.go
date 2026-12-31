package controllers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const maxClaudeTranscriptImportBytes = 64 << 20

var validClaudeSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type templateizeSessionRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	WaitForIdle bool   `json:"wait_for_idle,omitempty"`
}

func (c *SessionController) TemplateizeSession(ctx echo.Context) error {
	if c.contextTemplateRepo == nil {
		return echo.NewHTTPError(http.StatusNotImplemented, "session context templates are unavailable")
	}
	sessionID := ctx.Param("sessionId")
	session := c.getSessionManager().GetSession(sessionID)
	var remoteRoute *repositories.SessionRoute
	if c.sessionRouteRepo != nil {
		remoteRoute, _ = c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
	}
	if session == nil && remoteRoute == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Session not found")
	}
	ownerUserID, scope, teamID, status := "", entities.ScopeUser, "", ""
	if session != nil {
		ownerUserID, scope, teamID, status = session.UserID(), session.Scope(), session.TeamID(), session.Status()
	} else {
		ownerUserID, scope, teamID, status = remoteRoute.UserID, entities.ResourceScope(remoteRoute.Scope), remoteRoute.TeamID, remoteRoute.Status
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || !authz.CanModifyResource(ownerUserID, string(scope), teamID) {
		return echo.NewHTTPError(http.StatusForbidden, "You don't have permission to templateize this session")
	}
	if !workspaceHasPermission(ctx.Request().Context(), entities.PermissionWorkspaceCreate) {
		return workspaceAccessDenied()
	}
	var input templateizeSessionRequest
	if err := ctx.Bind(&input); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	forkID := ctx.Param("forkId")
	if forkID != "" {
		id, err := uuid.Parse(forkID)
		if err != nil || id.String() != forkID {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid fork ID")
		}
		if c.sessionStateStore == nil {
			return echo.NewHTTPError(http.StatusNotImplemented, "fork snapshots unavailable")
		}
	}
	if session == nil && forkID == "" {
		if recovered, recoverErr := c.recoverPendingContextTemplate(ctx.Request().Context(), sessionID, remoteRoute); recoverErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "template created but finalization is pending").SetInternal(recoverErr)
		} else if recovered != nil {
			return ctx.JSON(http.StatusCreated, recovered)
		}
	}
	if status == "running" {
		if !input.WaitForIdle {
			return echo.NewHTTPError(http.StatusConflict, "session is busy")
		}
		deadline := time.Now().Add(30 * time.Second)
		for status == "running" && time.Now().Before(deadline) {
			select {
			case <-ctx.Request().Context().Done():
				return ctx.Request().Context().Err()
			case <-time.After(250 * time.Millisecond):
				if session != nil {
					status = session.Status()
				} else if refreshed, _ := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID); refreshed != nil {
					status = refreshed.Status
				}
			}
		}
		if status == "running" {
			return echo.NewHTTPError(http.StatusConflict, "session is busy")
		}
	}
	snapshotManager, remoteSnapshot := c.getSessionManager().(repositories.SessionContextSnapshotManager)
	tunneledSnapshot := remoteRoute != nil && remoteRoute.ManagerID != "" && remoteRoute.RemoteSessionID != "" && c.esmControlTunnel != nil && c.esmControlTunnel.IsConnected(ctx.Request().Context(), remoteRoute.ManagerID)
	checkpointer, localSnapshot := c.getSessionManager().(repositories.SessionCheckpointer)
	if !tunneledSnapshot && !remoteSnapshot && (!localSnapshot || c.sessionStateStore == nil) {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "template_unsupported")
	}
	templateID := "tpl_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	agentType, sessionProfileID, tags := c.templateLaunchContext(ctx.Request().Context(), sessionID, session, remoteRoute)
	template := &entities.SessionContextTemplate{ID: templateID, SourceSessionID: sessionID, SnapshotID: templateID, Name: input.Name, Description: strings.TrimSpace(input.Description), OwnerUserID: ownerUserID, Scope: scope, TeamID: teamID, AgentType: agentType, SessionProfileID: sessionProfileID, Tags: tags, Status: entities.SessionContextTemplatePreparing, CreatedAt: time.Now().UTC()}
	if err := c.createWorkspace(ctx.Request().Context(), template); err != nil {
		if errors.Is(err, errWorkspaceAccess) {
			return workspaceAccessDenied()
		}
		return echo.NewHTTPError(http.StatusConflict, "failed to reserve context template")
	}
	rollback := true
	defer func() {
		if rollback {
			if forkID != "" {
				if deleter, ok := c.sessionStateStore.(services.SessionStateDeleter); ok {
					if deleteErr := deleter.Delete(context.WithoutCancel(ctx.Request().Context()), templateID); deleteErr != nil {
						log.Printf("failed to remove fork snapshot %s: %v", templateID, deleteErr)
					}
				}
			}
			c.rollbackWorkspaceReservation(context.WithoutCancel(ctx.Request().Context()), template)
		}
	}()
	if tunneledSnapshot {
		if err := c.manageTunneledContextSnapshot(ctx.Request().Context(), remoteRoute, templateID, http.MethodPost); err != nil {
			return workspaceSnapshotError(err)
		}
	} else if remoteSnapshot {
		if err := snapshotManager.CreateSessionContextSnapshot(ctx.Request().Context(), sessionID, templateID); err != nil {
			return workspaceSnapshotError(err)
		}
	} else {
		if err := checkpointer.CheckpointSessionState(ctx.Request().Context(), sessionID); err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to checkpoint session").SetInternal(err)
		}
		snapshot, err := c.sessionStateStore.Load(ctx.Request().Context(), sessionID)
		if errors.Is(err, os.ErrNotExist) {
			return echo.NewHTTPError(http.StatusConflict, "snapshot_unavailable")
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusUnprocessableEntity, "template_not_portable").SetInternal(err)
		}
		defer func() { _ = snapshot.Close() }()
		if err := c.sessionStateStore.Save(ctx.Request().Context(), templateID, snapshot); err != nil {
			return workspaceSnapshotError(err)
		}
	}
	if forkID != "" {
		requestCtx := ctx.Request().Context()
		if err := c.promoteWorkspaceFork(requestCtx, templateID, forkID); err != nil {
			return echo.NewHTTPError(http.StatusUnprocessableEntity, "fork snapshot unavailable").SetInternal(err)
		}
		if err := c.finalizeWorkspaceReservation(requestCtx, template); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to finalize workspace").SetInternal(err)
		}
		rollback = false
		return ctx.JSON(http.StatusCreated, template)
	}
	if tunneledSnapshot {
		if err := c.retireTunneledContextSource(ctx.Request().Context(), remoteRoute); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to retire source session").SetInternal(err)
		}
	} else if err := c.sessionCreator.DeleteSessionByID(sessionID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to retire source session").SetInternal(err)
	}
	if c.sessionRouteRepo != nil {
		if route, routeErr := c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID); routeErr == nil && route != nil {
			route.Status, route.ContextTemplateID, route.StatusUpdatedAt = "templated", templateID, time.Now().UTC()
			if routeErr = c.sessionRouteRepo.Save(ctx.Request().Context(), route); routeErr != nil {
				// The snapshot and source retirement have completed. Keep the
				// preparing reservation so a retry can finish this transition;
				// ready must never be published before its source tombstone.
				rollback = false
				return echo.NewHTTPError(http.StatusInternalServerError, "template created but finalization is pending").SetInternal(routeErr)
			}
		}
	}
	c.cleanupSessionConfiguration(ctx.Request().Context(), sessionID)
	c.revokeGitHubBrokerLeases(ctx.Request().Context(), sessionID)
	if err := c.finalizeWorkspaceReservation(ctx.Request().Context(), template); err != nil {
		rollback = false
		return echo.NewHTTPError(http.StatusInternalServerError, "template created but finalization is pending").SetInternal(err)
	}
	rollback = false
	return ctx.JSON(http.StatusCreated, template)
}

// recoverPendingContextTemplate completes a templateization that already
// preserved its snapshot and retired its source but lost a route or template
// finalization write. A missing live source is required by the caller, and the
// preparing reservation is the durable recovery marker.
func (c *SessionController) recoverPendingContextTemplate(ctx context.Context, sessionID string, route *repositories.SessionRoute) (*entities.SessionContextTemplate, error) {
	if c.contextTemplateRepo == nil || c.sessionRouteRepo == nil || route == nil {
		return nil, nil
	}
	authzTemplates, err := c.contextTemplateRepo.List(ctx, repositories.SessionContextTemplateFilter{UserID: route.UserID, TeamIDs: []string{route.TeamID}})
	if err != nil {
		return nil, err
	}
	var pending *entities.SessionContextTemplate
	for _, candidate := range authzTemplates {
		if candidate.SourceSessionID == sessionID && candidate.Status == entities.SessionContextTemplatePreparing &&
			candidate.OwnerUserID == route.UserID && effectiveWorkspaceScope(candidate.Scope) == effectiveWorkspaceScope(entities.ResourceScope(route.Scope)) && candidate.TeamID == route.TeamID {
			if pending != nil {
				return nil, errors.New("multiple preparing context templates for source session")
			}
			pending = candidate
		}
	}
	if pending == nil {
		return nil, nil
	}
	if _, ok := auth.AuthorizeWorkspace[auth.WorkspaceCreate](ctx, pending); !ok {
		return nil, errWorkspaceAccess
	}
	if route.Status != "templated" || route.ContextTemplateID != pending.ID {
		route.Status, route.ContextTemplateID, route.StatusUpdatedAt = "templated", pending.ID, time.Now().UTC()
		if err := c.sessionRouteRepo.Save(ctx, route); err != nil {
			return nil, err
		}
	}
	if err := c.finalizeWorkspaceReservation(ctx, pending); err != nil {
		return nil, err
	}
	return pending, nil
}

func workspaceSnapshotError(err error) error {
	if errors.Is(err, repositories.ErrWorkspaceSnapshotsDisabled) {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "template_unsupported").SetInternal(err)
	}
	return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to preserve template snapshot").SetInternal(err)
}

// SaveSessionAsWorkspace is the canonical workspace API. TemplateizeSession is
// retained as a backwards-compatible alias for older clients.
func (c *SessionController) SaveSessionAsWorkspace(ctx echo.Context) error {
	return c.TemplateizeSession(ctx)
}

// ImportClaudeWorkspace converts a local Claude JSONL transcript into the
// existing immutable Workspace representation. The client never supplies an
// archive, so imported data cannot place arbitrary files in the runtime home.
func (c *SessionController) ImportClaudeWorkspace(ctx echo.Context) error {
	if c.contextTemplateRepo == nil || c.sessionStateStore == nil {
		return echo.NewHTTPError(http.StatusNotImplemented, "workspace imports are unavailable")
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil {
		return echo.NewHTTPError(http.StatusUnauthorized)
	}
	if !workspaceHasPermission(ctx.Request().Context(), entities.PermissionWorkspaceImport) {
		return workspaceAccessDenied()
	}
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxClaudeTranscriptImportBytes+(1<<20))
	parseErr := ctx.Request().ParseMultipartForm(1 << 20)
	if ctx.Request().MultipartForm != nil {
		defer func() { _ = ctx.Request().MultipartForm.RemoveAll() }()
	}
	if parseErr != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid or oversized multipart upload")
	}
	scope := entities.ResourceScope(strings.TrimSpace(ctx.FormValue("scope")))
	teamID := strings.TrimSpace(ctx.FormValue("team_id"))
	if scope == "" {
		scope = entities.ScopeUser
	}
	if scope != entities.ScopeUser && scope != entities.ScopeTeam {
		return echo.NewHTTPError(http.StatusBadRequest, "scope must be user or team")
	}
	resolvedScope, resolvedTeamID := authz.ResolveScope(string(scope), teamID)
	scope, teamID = entities.ResourceScope(resolvedScope), resolvedTeamID
	if scope == entities.ScopeTeam && teamID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "team_id is required for team scope")
	}
	if scope == entities.ScopeTeam && !authz.CanAccessTeam(teamID) {
		return echo.NewHTTPError(http.StatusForbidden, "user cannot create workspaces in the requested scope")
	}

	file, header, err := ctx.Request().FormFile("transcript")
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "transcript file is required")
	}
	defer func() { _ = file.Close() }()

	sessionID, err := inspectClaudeTranscript(file)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if sessionID == "" && header != nil {
		filenameID := strings.TrimSuffix(filepath.Base(header.Filename), filepath.Ext(header.Filename))
		if validClaudeSessionID.MatchString(filenameID) {
			sessionID = filenameID
		}
	}
	if !validClaudeSessionID.MatchString(sessionID) {
		return echo.NewHTTPError(http.StatusBadRequest, "Claude session ID is missing or invalid")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "transcript is not seekable")
	}

	templateID := "tpl_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ownerUserID := authz.PersonalScope.UserID
	if ownerUserID == "" && authz.User != nil {
		ownerUserID = string(authz.User.ID())
	}
	name := strings.TrimSpace(ctx.FormValue("name"))
	if name == "" {
		name = "Claude session " + sessionID
	}
	template := &entities.SessionContextTemplate{
		ID: templateID, SourceSessionID: "import:" + templateID, SnapshotID: templateID,
		Name: name, Description: strings.TrimSpace(ctx.FormValue("description")),
		OwnerUserID: ownerUserID, Scope: scope, TeamID: teamID, AgentType: "claude-acp",
		Status: entities.SessionContextTemplateReady, CreatedAt: time.Now().UTC(),
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceImport](requestCtx, template)
	if !ok {
		return workspaceAccessDenied()
	}
	archiveReader, archiveWriter := io.Pipe()
	packErr := make(chan error, 1)
	go func() {
		err := sessionstate.PackClaudeTranscript(archiveWriter, sessionID, file)
		_ = archiveWriter.CloseWithError(err)
		packErr <- err
	}()
	if err := c.sessionStateStore.Save(ctx.Request().Context(), templateID, archiveReader); err != nil {
		_ = archiveReader.CloseWithError(err)
		packFailure := <-packErr
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to preserve imported workspace").SetInternal(errors.Join(err, packFailure))
	}
	if err := <-packErr; err != nil {
		if deleter, ok := c.sessionStateStore.(services.SessionStateDeleter); ok {
			_ = deleter.Delete(context.Background(), templateID)
		}
		return echo.NewHTTPError(http.StatusBadRequest, "failed to encode Claude transcript").SetInternal(err)
	}

	if !grant.Matches(requestCtx, template) {
		if deleter, ok := c.sessionStateStore.(services.SessionStateDeleter); ok {
			_ = deleter.Delete(context.WithoutCancel(requestCtx), templateID)
		}
		return workspaceAccessDenied()
	}
	if err := c.contextTemplateRepo.Create(requestCtx, template); err != nil {
		if deleter, ok := c.sessionStateStore.(services.SessionStateDeleter); ok {
			_ = deleter.Delete(context.WithoutCancel(ctx.Request().Context()), templateID)
		}
		return echo.NewHTTPError(http.StatusConflict, "failed to create imported workspace").SetInternal(err)
	}
	return ctx.JSON(http.StatusCreated, template)
}

func inspectClaudeTranscript(file io.ReadSeeker) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(io.LimitReader(file, maxClaudeTranscriptImportBytes+1))
	scanner.Buffer(make([]byte, 64<<10), maxClaudeTranscriptImportBytes)
	var sessionID string
	records := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		records++
		var record struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return "", fmt.Errorf("invalid Claude JSONL record %d", records)
		}
		if record.SessionID == "" {
			continue
		}
		if sessionID != "" && sessionID != record.SessionID {
			return "", fmt.Errorf("transcript contains multiple Claude session IDs")
		}
		sessionID = record.SessionID
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("invalid or oversized Claude transcript")
	}
	if records == 0 {
		return "", fmt.Errorf("claude transcript is empty")
	}
	return sessionID, nil
}

func (c *SessionController) retireTunneledContextSource(ctx context.Context, route *repositories.SessionRoute) error {
	enqueuer, ok := c.esmControlTunnel.(esmControlEnqueuer)
	if !ok {
		return errors.New("external session manager lifecycle queue is unavailable")
	}
	target := "http://esm.local/api/v1/sessions/" + url.PathEscape(route.RemoteSessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return err
	}
	_, err = enqueuer.Enqueue(ctx, route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	return err
}

func (c *SessionController) checkpointTunneledRuntimeSnapshot(ctx context.Context, route *repositories.SessionRoute, snapshotID string) error {
	target := "http://session.local/internal/checkpoint-session-state?snapshot_id=" + url.QueryEscape(snapshotID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
	if err != nil {
		return err
	}
	tunnelID := route.ManagerID
	if route.Transport == repositories.SessionRouteTransportDirectRuntime {
		tunnelID = route.SessionID
	}
	resp, err := c.esmControlTunnel.Do(ctx, tunnelID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		log.Printf("failed to checkpoint tunneled context template source %s: %v", route.SessionID, err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotImplemented {
		return repositories.ErrWorkspaceSnapshotsDisabled
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if detail == "" {
			detail = resp.Status
		}
		err := fmt.Errorf("checkpoint tunneled context template source returned %s: %s", resp.Status, detail)
		log.Printf("failed to checkpoint tunneled context template source %s: %v", route.SessionID, err)
		return err
	}
	return nil
}

func (c *SessionController) loadWorkspace(ctx echo.Context, permission entities.Permission) (*entities.SessionContextTemplate, error) {
	if !workspaceHasPermission(ctx.Request().Context(), permission) {
		return nil, workspaceAccessDenied()
	}
	if c.contextTemplateRepo == nil {
		return nil, echo.NewHTTPError(http.StatusNotImplemented, "session context templates are unavailable")
	}
	id := ctx.Param("workspaceId")
	if id == "" {
		id = ctx.Param("templateId")
	}
	template, err := c.contextTemplateRepo.Get(ctx.Request().Context(), id)
	if err != nil {
		return nil, err
	}
	if template == nil || template.ID != id {
		return nil, echo.NewHTTPError(http.StatusNotFound, "context template not found")
	}
	return template, nil
}

func (c *SessionController) ListSessionContextTemplates(ctx echo.Context) error {
	if c.contextTemplateRepo == nil {
		return echo.NewHTTPError(http.StatusNotImplemented, "session context templates are unavailable")
	}
	items, err := c.listAuthorizedWorkspaces(ctx.Request().Context(), false)
	if err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"templates": items})
}

func (c *SessionController) ListWorkspaces(ctx echo.Context) error {
	if c.contextTemplateRepo == nil {
		return echo.NewHTTPError(http.StatusNotImplemented, "workspaces are unavailable")
	}
	items, err := c.listAuthorizedWorkspaces(ctx.Request().Context(), false)
	if err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"workspaces": items})
}

func (c *SessionController) GetWorkspace(ctx echo.Context) error {
	return c.GetSessionContextTemplate(ctx)
}

func (c *SessionController) UpdateWorkspace(ctx echo.Context) error {
	return c.UpdateSessionContextTemplate(ctx)
}

func (c *SessionController) DeleteWorkspace(ctx echo.Context) error {
	return c.DeleteSessionContextTemplate(ctx)
}

func (c *SessionController) GetSessionContextTemplate(ctx echo.Context) error {
	template, err := c.loadWorkspace(ctx, entities.PermissionWorkspaceRead)
	if err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceRead](requestCtx, template)
	if !ok || !grant.Matches(requestCtx, template) {
		return workspaceAccessDenied()
	}
	return ctx.JSON(http.StatusOK, template)
}

func (c *SessionController) UpdateSessionContextTemplate(ctx echo.Context) error {
	template, err := c.loadWorkspace(ctx, entities.PermissionWorkspaceUpdate)
	if err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceUpdate](requestCtx, template)
	if !ok {
		return workspaceAccessDenied()
	}
	var input struct {
		Name             *string            `json:"name"`
		Description      *string            `json:"description"`
		Tags             *map[string]string `json:"tags"`
		AllowPersonalUse *bool              `json:"allow_personal_use"`
	}
	if err := ctx.Bind(&input); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if input.Name != nil {
		template.Name = strings.TrimSpace(*input.Name)
		if template.Name == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "name is required")
		}
	}
	if input.AllowPersonalUse != nil {
		if template.Scope != entities.ScopeTeam {
			return echo.NewHTTPError(http.StatusBadRequest, "allow_personal_use is only supported for team workspaces")
		}
		template.AllowPersonalUse = *input.AllowPersonalUse
	}
	if input.Description != nil {
		template.Description = strings.TrimSpace(*input.Description)
	}
	if input.Tags != nil {
		tags, err := normalizeWorkspaceTags(*input.Tags)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		template.Tags = tags
	}
	if !grant.Matches(requestCtx, template) {
		return workspaceAccessDenied()
	}
	if err := c.contextTemplateRepo.Update(requestCtx, template); err != nil {
		if apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "workspace changed while saving; reload and try again")
		}
		return err
	}
	return ctx.JSON(http.StatusOK, template)
}

func normalizeWorkspaceTags(input map[string]string) (map[string]string, error) {
	tags := make(map[string]string, len(input))
	for key, value := range input {
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" || value == "" {
			return nil, errors.New("workspace tags require non-empty keys and values")
		}
		if _, exists := tags[key]; exists {
			return nil, errors.New("workspace tags require unique keys")
		}
		tags[key] = value
	}
	return tags, nil
}

func (c *SessionController) DeleteSessionContextTemplate(ctx echo.Context) error {
	template, err := c.loadWorkspace(ctx, entities.PermissionWorkspaceDelete)
	if err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceDelete](requestCtx, template)
	if !ok {
		return workspaceAccessDenied()
	}
	snapshotManager, remoteSnapshot := c.getSessionManager().(repositories.SessionContextSnapshotManager)
	deleter, localSnapshot := c.sessionStateStore.(services.SessionStateDeleter)
	centralSnapshot := strings.HasPrefix(template.SourceSessionID, "import:")
	var remoteRoute *repositories.SessionRoute
	if !centralSnapshot && c.sessionRouteRepo != nil {
		remoteRoute, err = c.sessionRouteRepo.Get(requestCtx, template.SourceSessionID)
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "template source route unavailable")
		}
		// Direct runners upload to the parent store. The manager never holds the snapshot.
		centralSnapshot = remoteRoute != nil && remoteRoute.Transport == repositories.SessionRouteTransportDirectRuntime
	}
	tunneledSnapshot := !centralSnapshot && remoteRoute != nil && remoteRoute.ManagerID != "" && remoteRoute.RemoteSessionID != "" && c.esmControlTunnel != nil && c.esmControlTunnel.IsConnected(requestCtx, remoteRoute.ManagerID)
	if !localSnapshot && (centralSnapshot || (!tunneledSnapshot && !remoteSnapshot)) {
		return echo.NewHTTPError(http.StatusNotImplemented, "template snapshot deletion is unavailable")
	}
	if !grant.Matches(requestCtx, template) {
		return workspaceAccessDenied()
	}
	if err := c.contextTemplateRepo.Delete(requestCtx, template); err != nil {
		if apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "workspace changed while deleting; reload and try again")
		}
		return err
	}
	var deleteErr error
	if centralSnapshot {
		deleteErr = deleter.Delete(ctx.Request().Context(), template.SnapshotID)
	} else if tunneledSnapshot {
		deleteErr = c.manageTunneledContextSnapshot(ctx.Request().Context(), remoteRoute, template.SnapshotID, http.MethodDelete)
	} else if remoteSnapshot {
		deleteErr = snapshotManager.DeleteSessionContextSnapshot(ctx.Request().Context(), template.SnapshotID)
	} else {
		deleteErr = deleter.Delete(ctx.Request().Context(), template.SnapshotID)
	}
	if deleteErr != nil {
		log.Printf("failed to delete orphaned template snapshot %s: %v", template.SnapshotID, deleteErr)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionController) manageTunneledContextSnapshot(ctx context.Context, route *repositories.SessionRoute, snapshotID, method string) error {
	if method == http.MethodPost && route.Transport == repositories.SessionRouteTransportDirectRuntime {
		return c.checkpointTunneledRuntimeSnapshot(ctx, route, snapshotID)
	}
	target := "http://esm.local/api/v1/sessions/" + url.PathEscape(route.RemoteSessionID) + "/context-snapshots/" + url.PathEscape(snapshotID)
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return err
	}
	resp, err := c.esmControlTunnel.Do(ctx, route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if method == http.MethodPost && resp.StatusCode == http.StatusNotImplemented {
			return repositories.ErrWorkspaceSnapshotsDisabled
		}
		return errors.New(resp.Status)
	}
	return nil
}

func (c *SessionController) resolveContextTemplate(ctx echo.Context, req *entities.StartRequest) (*entities.SessionContextTemplate, error) {
	var selected *auth.WorkspaceGrant[auth.WorkspaceUse]
	if req.WorkspaceSelector != nil {
		if req.WorkspaceID != "" || req.ContextTemplateID != "" {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_selector and workspace_id are mutually exclusive")
		}
		if req.Params != nil && req.Params.ResumeFrom != "" {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_selector and resume_from are mutually exclusive")
		}
		workspace, err := c.resolveWorkspaceSelector(ctx, req.WorkspaceSelector)
		if err != nil {
			return nil, err
		}
		grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceUse](ctx.Request().Context(), workspace)
		if !ok {
			return nil, workspaceAccessDenied()
		}
		selected = &grant
		req.WorkspaceID = workspace.ID
		// Persist the concrete workspace on the created session. The selector
		// remains on the SlackBot and is intentionally re-evaluated for the next
		// new session rather than during restarts of this one.
		req.WorkspaceSelector = nil
	}
	workspaceID := req.WorkspaceID
	if workspaceID == "" {
		workspaceID = req.ContextTemplateID
	}
	if req.WorkspaceID != "" && req.ContextTemplateID != "" && req.WorkspaceID != req.ContextTemplateID {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_id and context_template_id must match when both are provided")
	}
	if workspaceID == "" {
		if req.Params != nil && strings.HasPrefix(strings.TrimSpace(req.Params.ResumeFrom), "tpl_") {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace snapshots require workspace_id")
		}
		return nil, nil
	}
	if c.contextTemplateRepo == nil {
		return nil, echo.NewHTTPError(http.StatusNotImplemented, "session context templates are unavailable")
	}
	if !workspaceHasPermission(ctx.Request().Context(), entities.PermissionWorkspaceUse) {
		return nil, workspaceAccessDenied()
	}
	template, err := c.contextTemplateRepo.Get(ctx.Request().Context(), workspaceID)
	if err != nil {
		return nil, err
	}
	if selected != nil && !selected.Matches(ctx.Request().Context(), template) {
		return nil, echo.NewHTTPError(http.StatusConflict, "selected workspace changed")
	}
	if template == nil || template.ID != workspaceID || template.Status != entities.SessionContextTemplateReady {
		return nil, echo.NewHTTPError(http.StatusNotFound, "context template not found")
	}
	requestCtx := ctx.Request().Context()
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceUse](requestCtx, template)
	if !ok || !grant.Matches(requestCtx, template) {
		return nil, workspaceAccessDenied()
	}
	if !template.AllowsPersonalRestore(req.Scope, req.TeamID) && (req.Scope != effectiveWorkspaceScope(template.Scope) || req.TeamID != template.TeamID) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "session scope must match context template scope")
	}
	launch, ok := auth.AuthorizeWorkspaceLaunch(requestCtx, template, req.Scope, req.TeamID)
	if !ok {
		return nil, workspaceAccessDenied()
	}
	ctx.Set(workspaceLaunchContextKey, launch)
	if req.Params == nil {
		req.Params = &entities.SessionParams{}
	}
	if req.Params.ResumeFrom != "" {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_id and resume_from are mutually exclusive")
	}
	if len(template.Tags) == 0 && c.sessionRouteRepo != nil {
		if route, routeErr := c.sessionRouteRepo.Get(ctx.Request().Context(), template.SourceSessionID); routeErr == nil && route != nil {
			template.AgentType, template.SessionProfileID, template.Tags = c.templateLaunchContext(ctx.Request().Context(), template.SourceSessionID, nil, route)

		}
	}
	applyContextTemplateLaunch(req, template)
	req.Params.ResumeFrom = template.SnapshotID
	return template, nil
}

func (c *SessionController) resolveWorkspaceSelector(ctx echo.Context, selector *entities.WorkspaceSelector) (*entities.SessionContextTemplate, error) {
	if c.contextTemplateRepo == nil {
		return nil, echo.NewHTTPError(http.StatusNotImplemented, "workspaces are unavailable")
	}
	selector.ID = strings.TrimSpace(selector.ID)
	selector.Name = strings.TrimSpace(selector.Name)
	if selector.ID == "" && selector.Name == "" && len(selector.Tags) == 0 {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_selector requires id, name, or tags")
	}
	normalizedTags := make(map[string]string, len(selector.Tags))
	for key, value := range selector.Tags {
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" || value == "" {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "workspace_selector tags require non-empty keys and values")
		}
		normalizedTags[key] = value
	}
	selector.Tags = normalizedTags
	items, err := c.listAuthorizedWorkspaces(ctx.Request().Context(), true)
	if err != nil {
		return nil, err
	}
	matches := make([]*entities.SessionContextTemplate, 0, 1)
	for _, item := range items {
		if item.Status != entities.SessionContextTemplateReady || (selector.ID != "" && item.ID != selector.ID) || (selector.Name != "" && item.Name != selector.Name) {
			continue
		}
		matched := true
		for key, value := range selector.Tags {
			if item.Tags[key] != value {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return nil, echo.NewHTTPError(http.StatusNotFound, "workspace selector matched no ready workspace")
	}
	if len(matches) > 1 {
		return nil, echo.NewHTTPError(http.StatusConflict, "workspace selector matched multiple workspaces")
	}
	return matches[0], nil
}

// resolveStartWorkspace accepts either an existing workspace or a live source
// session. A live source is checkpointed into a new immutable workspace without
// changing or retiring the source session, then follows the normal workspace
// restore path.
func (c *SessionController) resolveStartWorkspace(ctx echo.Context, req *entities.StartRequest, dryRun bool) (*entities.SessionContextTemplate, error) {
	if strings.TrimSpace(req.SrcSessionID) == "" {
		return c.resolveContextTemplate(ctx, req)
	}
	req.SrcSessionID = strings.TrimSpace(req.SrcSessionID)
	if req.WorkspaceID != "" || req.ContextTemplateID != "" || req.WorkspaceSelector != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "src_session_id and workspace_id are mutually exclusive")
	}
	if req.Params != nil && req.Params.ResumeFrom != "" {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "src_session_id and resume_from are mutually exclusive")
	}

	template, err := c.snapshotSourceSessionAsWorkspace(ctx, req.SrcSessionID, req.Scope, req.TeamID, !dryRun)
	if err != nil {
		return nil, err
	}
	req.WorkspaceID = template.ID
	if dryRun {
		applyContextTemplateLaunch(req, template)
		if req.Params == nil {
			req.Params = &entities.SessionParams{}
		}
		req.Params.ResumeFrom = template.SnapshotID
		return template, nil
	}
	return c.resolveContextTemplate(ctx, req)
}

func (c *SessionController) snapshotSourceSessionAsWorkspace(ctx echo.Context, sessionID string, targetScope entities.ResourceScope, targetTeamID string, persist bool) (*entities.SessionContextTemplate, error) {
	if c.contextTemplateRepo == nil {
		return nil, echo.NewHTTPError(http.StatusNotImplemented, "workspaces are unavailable")
	}
	session := c.getSessionManager().GetSession(sessionID)
	var remoteRoute *repositories.SessionRoute
	if c.sessionRouteRepo != nil {
		remoteRoute, _ = c.sessionRouteRepo.Get(ctx.Request().Context(), sessionID)
	}
	if session == nil && remoteRoute == nil {
		return nil, echo.NewHTTPError(http.StatusNotFound, "source session not found")
	}

	ownerUserID, scope, teamID, status := "", entities.ScopeUser, "", ""
	if session != nil {
		ownerUserID, scope, teamID, status = session.UserID(), session.Scope(), session.TeamID(), session.Status()
	} else {
		ownerUserID, scope, teamID, status = remoteRoute.UserID, entities.ResourceScope(remoteRoute.Scope), remoteRoute.TeamID, remoteRoute.Status
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || !authz.CanAccessResource(ownerUserID, string(scope), teamID) {
		return nil, echo.NewHTTPError(http.StatusForbidden, "source session access denied")
	}
	if targetScope != scope || targetTeamID != teamID {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "session scope must match source session scope")
	}
	if status == "running" {
		return nil, echo.NewHTTPError(http.StatusConflict, "source session is busy")
	}

	snapshotManager, remoteSnapshot := c.getSessionManager().(repositories.SessionContextSnapshotManager)
	tunneledSnapshot := remoteRoute != nil && remoteRoute.ManagerID != "" && remoteRoute.RemoteSessionID != "" && c.esmControlTunnel != nil && c.esmControlTunnel.IsConnected(ctx.Request().Context(), remoteRoute.ManagerID)
	checkpointer, localSnapshot := c.getSessionManager().(repositories.SessionCheckpointer)
	if !tunneledSnapshot && !remoteSnapshot && (!localSnapshot || c.sessionStateStore == nil) {
		return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "workspace_unsupported")
	}

	templateID := "<generated-at-apply>"
	if persist {
		templateID = "tpl_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	agentType, sessionProfileID, tags := c.templateLaunchContext(ctx.Request().Context(), sessionID, session, remoteRoute)
	template := &entities.SessionContextTemplate{
		ID: templateID, SourceSessionID: sessionID, SnapshotID: templateID,
		Name: "Session " + sessionID, OwnerUserID: ownerUserID, Scope: scope,
		TeamID: teamID, AgentType: agentType, SessionProfileID: sessionProfileID,
		Tags: tags, Status: entities.SessionContextTemplatePreparing, CreatedAt: time.Now().UTC(),
	}
	if _, ok := auth.AuthorizeWorkspace[auth.WorkspaceCreate](ctx.Request().Context(), template); !ok ||
		!workspaceHasPermission(ctx.Request().Context(), entities.PermissionWorkspaceUse) {
		return nil, workspaceAccessDenied()
	}
	if !persist {
		template.Status = entities.SessionContextTemplateReady
		return template, nil
	}
	if err := c.createWorkspace(ctx.Request().Context(), template); err != nil {
		if errors.Is(err, errWorkspaceAccess) {
			return nil, workspaceAccessDenied()
		}
		return nil, echo.NewHTTPError(http.StatusConflict, "failed to reserve workspace")
	}
	rollback := true
	defer func() {
		if rollback {
			c.rollbackWorkspaceReservation(context.WithoutCancel(ctx.Request().Context()), template)
		}
	}()

	if tunneledSnapshot {
		if err := c.manageTunneledContextSnapshot(ctx.Request().Context(), remoteRoute, templateID, http.MethodPost); err != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to preserve workspace snapshot").SetInternal(err)
		}
	} else if remoteSnapshot {
		if err := snapshotManager.CreateSessionContextSnapshot(ctx.Request().Context(), sessionID, templateID); err != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to preserve workspace snapshot").SetInternal(err)
		}
	} else {
		if err := checkpointer.CheckpointSessionState(ctx.Request().Context(), sessionID); err != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to checkpoint source session").SetInternal(err)
		}
		snapshot, err := c.sessionStateStore.Load(ctx.Request().Context(), sessionID)
		if errors.Is(err, os.ErrNotExist) {
			return nil, echo.NewHTTPError(http.StatusConflict, "snapshot_unavailable")
		}
		if err != nil {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "workspace_not_portable").SetInternal(err)
		}
		defer func() { _ = snapshot.Close() }()
		if err := c.sessionStateStore.Save(ctx.Request().Context(), templateID, snapshot); err != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to preserve workspace snapshot").SetInternal(err)
		}
	}

	if err := c.finalizeWorkspaceReservation(ctx.Request().Context(), template); err != nil {
		rollback = false
		return nil, echo.NewHTTPError(http.StatusInternalServerError, "workspace created but finalization is pending").SetInternal(err)
	}
	rollback = false
	return template, nil
}

func (c *SessionController) templateLaunchContext(ctx context.Context, sessionID string, session entities.Session, route *repositories.SessionRoute) (string, string, map[string]string) {
	tags := map[string]string{}
	if session != nil {
		for key, value := range session.Tags() {
			tags[key] = value
		}
	} else if route != nil {
		for key, value := range route.Tags {
			tags[key] = value
		}
	}
	agentType := strings.TrimSpace(tags["agent_type"])
	profileID := strings.TrimSpace(tags["session_profile_id"])
	if store, ok := c.sessionRunnerStore.(sessionConfigurationStore); ok {
		if cfg, err := store.GetConfiguration(ctx, sessionID); err == nil && cfg != nil {
			var source entities.StartRequest
			if json.Unmarshal(cfg.Input, &source) == nil {
				for key, value := range source.Tags {
					if _, exists := tags[key]; !exists {
						tags[key] = value
					}
				}
				if agentType == "" && source.Params != nil {
					agentType = strings.TrimSpace(source.Params.AgentType)
				}
				if profileID == "" {
					profileID = strings.TrimSpace(source.SessionProfileID)
				}
			}
		}
	}
	return agentType, profileID, tags
}

func applyContextTemplateLaunch(req *entities.StartRequest, template *entities.SessionContextTemplate) {
	if req == nil || template == nil {
		return
	}
	if req.Tags == nil {
		req.Tags = map[string]string{}
	}
	// Source launch tags win because repository, branch and selector changes can
	// make the restored workspace or conversation incompatible with its snapshot.
	for key, value := range template.Tags {
		req.Tags[key] = value
		if key == sessionrunnercore.WorkloadIdentityTag && template.Scope == entities.ScopeTeam {
			req.WorkloadIdentityTeamID = template.TeamID
		}
	}
	if req.SessionProfileID == "" && !template.AllowsPersonalRestore(req.Scope, req.TeamID) {
		req.SessionProfileID = template.SessionProfileID
	}
	if req.Params == nil {
		req.Params = &entities.SessionParams{}
	}
	if req.Params.AgentType == "" {
		req.Params.AgentType = template.AgentType
	}
}

const workspaceLaunchContextKey = "authorized_workspace_launch"

func effectiveWorkspaceScope(scope entities.ResourceScope) entities.ResourceScope {
	if scope == "" {
		return entities.ScopeUser
	}
	return scope
}

func (c *SessionController) checkWorkspaceLaunch(ctx echo.Context, template *entities.SessionContextTemplate, req entities.StartRequest) error {
	if template == nil {
		return nil
	}
	grant, ok := ctx.Get(workspaceLaunchContextKey).(auth.WorkspaceLaunchGrant)
	requestCtx := ctx.Request().Context()
	current, err := c.contextTemplateRepo.Get(requestCtx, template.ID)
	if err != nil {
		return err
	}
	if !ok || !grant.Matches(requestCtx, current, req.Scope, req.TeamID) ||
		req.Params == nil || req.Params.ResumeFrom != current.SnapshotID {
		return echo.NewHTTPError(http.StatusConflict, "workspace changed while preparing session; reload and try again")
	}
	return nil
}

func (c *SessionController) recordContextTemplateUse(ctx echo.Context, template *entities.SessionContextTemplate, req entities.StartRequest) {
	if template == nil {
		return
	}
	grant, ok := ctx.Get(workspaceLaunchContextKey).(auth.WorkspaceLaunchGrant)
	requestCtx := ctx.Request().Context()
	current, err := c.contextTemplateRepo.Get(requestCtx, template.ID)
	if err != nil || !ok || !grant.Matches(requestCtx, current, req.Scope, req.TeamID) {
		return
	}
	now := time.Now().UTC()
	current.LastUsedAt = &now
	current.UseCount++
	if err := c.contextTemplateRepo.Update(requestCtx, current); err != nil {
		log.Printf("failed to update context template usage for %s: %v", template.ID, err)
	}
}

var errWorkspaceAccess = errors.New("context template access denied")

func workspaceAccessDenied() error {
	return echo.NewHTTPError(http.StatusForbidden, errWorkspaceAccess.Error())
}

func workspaceHasPermission(ctx context.Context, permission entities.Permission) bool {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && actor.HasPermission(permission)
}

func (c *SessionController) createWorkspace(ctx context.Context, template *entities.SessionContextTemplate) error {
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceCreate](ctx, template)
	if !ok || !grant.Matches(ctx, template) {
		return errWorkspaceAccess
	}
	return c.contextTemplateRepo.Create(ctx, template)
}

func (c *SessionController) finalizeWorkspaceReservation(ctx context.Context, template *entities.SessionContextTemplate) error {
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceCreate](ctx, template)
	if !ok || !grant.Matches(ctx, template) || template.Status != entities.SessionContextTemplatePreparing {
		return errWorkspaceAccess
	}
	ready := *template
	ready.Status = entities.SessionContextTemplateReady
	if err := c.contextTemplateRepo.Update(ctx, &ready); err != nil {
		return err
	}
	*template = ready
	return nil
}

func (c *SessionController) rollbackWorkspaceReservation(ctx context.Context, template *entities.SessionContextTemplate) {
	grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceCreate](ctx, template)
	if ok && grant.Matches(ctx, template) && template.Status == entities.SessionContextTemplatePreparing {
		if err := c.contextTemplateRepo.Delete(ctx, template); err != nil {
			log.Printf("failed to roll back workspace reservation %s: %v", template.ID, err)
		}
	}
}

func (c *SessionController) listAuthorizedWorkspaces(ctx context.Context, use bool) ([]*entities.SessionContextTemplate, error) {
	grant, authorized := auth.AuthorizeWorkspaceList(ctx, use)
	if !authorized {
		return nil, workspaceAccessDenied()
	}
	userID, teamIDs, ok := grant.Scope(ctx)
	if !ok {
		return nil, workspaceAccessDenied()
	}
	templates, err := c.contextTemplateRepo.List(ctx, repositories.SessionContextTemplateFilter{UserID: userID, TeamIDs: teamIDs})
	if err != nil {
		return nil, err
	}
	visible := make([]*entities.SessionContextTemplate, 0, len(templates))
	for _, template := range templates {
		if grant.Allows(ctx, template) {
			visible = append(visible, template)
		}
	}
	return visible, nil
}

func (c *SessionController) workspaceTombstone(ctx echo.Context, workspaceID string) error {
	response := map[string]string{"error": "session_templated"}
	requestCtx := ctx.Request().Context()
	if c.contextTemplateRepo != nil && workspaceID != "" && workspaceHasPermission(requestCtx, entities.PermissionWorkspaceRead) {
		template, err := c.contextTemplateRepo.Get(requestCtx, workspaceID)
		if err == nil {
			grant, ok := auth.AuthorizeWorkspace[auth.WorkspaceRead](requestCtx, template)
			if ok && template.ID == workspaceID && grant.Matches(requestCtx, template) {
				response["template_id"] = workspaceID
			}
		}
	}
	return ctx.JSON(http.StatusGone, response)
}

func (c *SessionController) promoteWorkspaceFork(ctx context.Context, snapshotID, forkID string) error {
	source, err := c.sessionStateStore.Load(ctx, snapshotID)
	if err != nil {
		return err
	}
	defer source.Close()
	archive, err := os.CreateTemp("", "workspace-fork-*")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	if err := sessionstate.PromoteFork(archive, source, forkID); err != nil {
		return err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return c.sessionStateStore.Save(ctx, snapshotID, archive)
}
