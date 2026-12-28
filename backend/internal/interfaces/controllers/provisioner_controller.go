package controllers

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	sessionallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type ProvisionerController struct {
	runners           core.Store
	templates         repositories.SessionContextTemplateRepository
	manager           ProvisionerManager
	allocationQueue   sessionallocation.Queue
	settingsRepo      repositories.SettingsRepository
	sessionRouteRepo  repositories.SessionRouteRepository
	stateStore        services.SessionStateStore
	templateSnapshots templateSnapshotSaver
}

type templateSnapshotSaver interface {
	SaveTemplateSnapshot(context.Context, string, string, http.Header, io.Reader) error
	LoadTemplateSnapshot(context.Context, string, string) (io.ReadCloser, error)
}

type ProvisionerManager interface {
	CurrentProvisionClaim(context.Context, string, string, string) (*services.ProvisionRequest, bool)
	ValidateProvisionerToken(token string) bool
	ValidateSessionControlToken(sessionID, token string) bool
	ConnectProvisioner(ctx context.Context, req services.ProvisionerConnectRequest) error
	ClaimProvisionRequest(ctx context.Context, sessionID, podName string) (*services.ProvisionRequest, bool, error)
	UpdateProvisionRequestStatus(ctx context.Context, sessionID, requestID string, req services.ProvisionRequestStatusUpdate) error
}

type sessionSuspendScheduler interface {
	ScheduleSessionSuspend(ctx context.Context, sessionID string) error
}

type terminatingSessionSuspender interface {
	SuspendSessionOnTermination(ctx context.Context, sessionID string) error
}

type sessionSettingsReader interface {
	CurrentSessionSettings(context.Context, string) (*sessionsettings.SessionSettings, error)
}

type externalRuntimeProfileProvider interface {
	ExternalRuntimeProfile() *sessionsettings.RuntimeProfile
}

type poolStockClaimer interface {
	ClaimPoolStockSession(context.Context, string, string, *sessionsettings.SessionSettings) error
}

func (pc *ProvisionerController) ClaimPoolStock(c echo.Context) error {
	claimer, ok := pc.manager.(poolStockClaimer)
	if !ok {
		return c.NoContent(http.StatusNotImplemented)
	}
	var request struct {
		Settings *sessionsettings.SessionSettings `json:"settings"`
	}
	if err := c.Bind(&request); err != nil || request.Settings == nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "settings are required"})
	}
	token := strings.TrimPrefix(c.Request().Header.Get("Authorization"), "Bearer ")
	if token == "" {
		return c.NoContent(http.StatusUnauthorized)
	}
	if err := claimer.ClaimPoolStockSession(c.Request().Context(), c.Param("sessionId"), token, request.Settings); err != nil {
		if errors.Is(err, services.ErrInvalidRunnerToken) {
			return c.NoContent(http.StatusUnauthorized)
		}
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (pc *ProvisionerController) externalRuntimeProfileSnapshot() (*sessionallocation.RuntimeProfileSnapshot, error) {
	provider, ok := pc.allocationQueue.(externalRuntimeProfileProvider)
	if !ok {
		return nil, errors.New("runtime profile is unavailable")
	}
	profile := provider.ExternalRuntimeProfile()
	data, err := json.Marshal(profile)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return &sessionallocation.RuntimeProfileSnapshot{Revision: hex.EncodeToString(sum[:]), Profile: profile}, nil
}

func NewProvisionerController(manager ProvisionerManager, allocationQueue sessionallocation.Queue, settingsRepo repositories.SettingsRepository, sessionRouteRepo repositories.SessionRouteRepository, stateStore ...services.SessionStateStore) *ProvisionerController {
	pc := &ProvisionerController{manager: manager, allocationQueue: allocationQueue, settingsRepo: settingsRepo, sessionRouteRepo: sessionRouteRepo}
	if len(stateStore) > 0 {
		pc.stateStore = stateStore[0]
	}
	return pc
}

func (pc *ProvisionerController) WithTemplateSnapshotSaver(saver templateSnapshotSaver) *ProvisionerController {
	pc.templateSnapshots = saver
	return pc
}

const maxSessionStateBytes = 1 << 30

type multipartStartResponse struct {
	UploadID string `json:"upload_id"`
	PartSize int64  `json:"part_size"`
}

func (pc *ProvisionerController) BeginSessionStateUpload(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateBegin)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	store, ok := pc.stateStore.(services.MultipartSessionStateStore)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "direct transfer is unavailable")
	}
	sessionID := grant.session
	if !grant.current(pc, c, stateBegin) {
		return c.NoContent(http.StatusForbidden)
	}
	uploadID, partSize, err := store.BeginMultipart(c.Request().Context(), sessionID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	if !grant.current(pc, c, stateBegin) {
		return c.NoContent(http.StatusForbidden)
	}
	return c.JSON(http.StatusOK, multipartStartResponse{UploadID: uploadID, PartSize: partSize})
}

func (pc *ProvisionerController) PresignSessionStatePart(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, statePart)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	store, ok := pc.stateStore.(services.MultipartSessionStateStore)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "direct transfer is unavailable")
	}
	sessionID := grant.session
	number, err := strconv.ParseInt(c.Param("partNumber"), 10, 32)
	if err != nil || number < 1 || number > maxSessionStateBytes/(8<<20) {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid part number"})
	}
	if !grant.current(pc, c, statePart) {
		return c.NoContent(http.StatusForbidden)
	}
	url, err := store.PresignPart(c.Request().Context(), sessionID, c.Param("uploadId"), int32(number))
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	if !grant.current(pc, c, statePart) {
		return c.NoContent(http.StatusForbidden)
	}
	return c.JSON(http.StatusOK, map[string]string{"url": url})
}

func (pc *ProvisionerController) CompleteSessionStateUpload(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateComplete)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	store, ok := pc.stateStore.(services.MultipartSessionStateStore)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "direct transfer is unavailable")
	}
	sessionID := grant.session
	var req struct {
		Parts []services.MultipartPart `json:"parts"`
	}
	if err := c.Bind(&req); err != nil || len(req.Parts) == 0 || len(req.Parts) > maxSessionStateBytes/(8<<20) {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "parts are required"})
	}
	if !grant.current(pc, c, stateComplete) {
		return c.NoContent(http.StatusForbidden)
	}
	if err := store.CompleteMultipart(c.Request().Context(), sessionID, c.Param("uploadId"), req.Parts); err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	return c.NoContent(http.StatusNoContent)
}

func (pc *ProvisionerController) AbortSessionStateUpload(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateAbort)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	store, ok := pc.stateStore.(services.MultipartSessionStateStore)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "direct transfer is unavailable")
	}
	sessionID := grant.session
	if !grant.current(pc, c, stateAbort) {
		return c.NoContent(http.StatusForbidden)
	}
	if err := store.AbortMultipart(c.Request().Context(), sessionID, c.Param("uploadId")); err != nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	return c.NoContent(http.StatusNoContent)
}

func (pc *ProvisionerController) PresignSessionStateDownload(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateDownload)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	store, ok := pc.stateStore.(services.MultipartSessionStateStore)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "direct transfer is unavailable")
	}
	sessionID := grant.session
	if snapshotID := strings.TrimSpace(c.QueryParam("snapshot_id")); snapshotID != "" {
		if !validTemplateSnapshotID(snapshotID) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid template snapshot ID"})
		}
		sessionID = snapshotID
	}
	if !grant.current(pc, c, stateDownload) {
		return c.NoContent(http.StatusForbidden)
	}
	url, err := store.PresignDownload(c.Request().Context(), sessionID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	if !grant.current(pc, c, stateDownload) {
		return c.NoContent(http.StatusForbidden)
	}
	return c.JSON(http.StatusOK, map[string]string{"url": url})
}

func (pc *ProvisionerController) SaveSessionState(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateSave)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	runtimeID := c.Param("sessionId")
	sessionID := grant.session
	if snapshotID := strings.TrimSpace(c.QueryParam("snapshot_id")); snapshotID != "" {
		if !validTemplateSnapshotID(snapshotID) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid template snapshot ID"})
		}
		if pc.templateSnapshots != nil {
			body := http.MaxBytesReader(c.Response(), c.Request().Body, maxSessionStateBytes)
			if !grant.current(pc, c, stateSave) {
				return c.NoContent(http.StatusForbidden)
			}
			if err := pc.templateSnapshots.SaveTemplateSnapshot(c.Request().Context(), runtimeID, snapshotID, c.Request().Header, body); err != nil {
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			}
			return c.NoContent(http.StatusNoContent)
		}
		sessionID = snapshotID
	}
	if pc.stateStore == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence is disabled"})
	}
	body := http.MaxBytesReader(c.Response(), c.Request().Body, maxSessionStateBytes)
	if !grant.current(pc, c, stateSave) {
		return c.NoContent(http.StatusForbidden)
	}
	if err := pc.stateStore.Save(c.Request().Context(), sessionID, body); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return c.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
		}
		log.Printf("[SESSION_STATE] Backup skipped because persistence backend is unavailable: %v", err)
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	return c.NoContent(http.StatusNoContent)
}

func validTemplateSnapshotID(id string) bool {
	if !strings.HasPrefix(id, "tpl_") || len(id) <= len("tpl_") || len(id) > 128 {
		return false
	}
	for _, r := range id[len("tpl_"):] {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func (pc *ProvisionerController) ScheduleSessionSuspend(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateSuspend)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}

	scheduler, ok := pc.manager.(sessionSuspendScheduler)
	if !ok || pc.stateStore == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence suspend is unavailable"})
	}
	if !grant.current(pc, c, stateSuspend) {
		return c.NoContent(http.StatusForbidden)
	}
	if err := scheduler.ScheduleSessionSuspend(c.Request().Context(), c.Param("sessionId")); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (pc *ProvisionerController) SuspendSessionOnTermination(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateTerminate)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}

	suspender, ok := pc.manager.(terminatingSessionSuspender)
	if !ok || pc.stateStore == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence suspend is unavailable"})
	}
	if !grant.current(pc, c, stateTerminate) {
		return c.NoContent(http.StatusForbidden)
	}
	if err := suspender.SuspendSessionOnTermination(c.Request().Context(), c.Param("sessionId")); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.NoContent(http.StatusNoContent)
}

func (pc *ProvisionerController) LoadSessionState(c echo.Context) error {
	grant, allowed := pc.stateGrant(c, stateLoad)
	if !allowed {
		return c.NoContent(http.StatusUnauthorized)
	}
	runtimeID := c.Param("sessionId")
	sessionID := grant.session
	if snapshotID := strings.TrimSpace(c.QueryParam("snapshot_id")); snapshotID != "" {
		if !validTemplateSnapshotID(snapshotID) {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid template snapshot ID"})
		}
		if pc.templateSnapshots != nil {
			if !grant.current(pc, c, stateLoad) {
				return c.NoContent(http.StatusForbidden)
			}
			body, err := pc.templateSnapshots.LoadTemplateSnapshot(c.Request().Context(), runtimeID, snapshotID)
			if err != nil {
				log.Printf("[SESSION_STATE] Parent template snapshot restore failed: %v", err)
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
			}
			defer body.Close()
			if !grant.current(pc, c, stateLoad) {
				return c.NoContent(http.StatusForbidden)
			}
			return c.Stream(http.StatusOK, "application/zstd", body)
		}
		sessionID = snapshotID
	}
	if pc.stateStore == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence is disabled"})
	}
	if !grant.current(pc, c, stateLoad) {
		return c.NoContent(http.StatusForbidden)
	}
	body, err := pc.stateStore.Load(c.Request().Context(), sessionID)
	if os.IsNotExist(err) {
		return c.NoContent(http.StatusNotFound)
	}
	if err != nil {
		log.Printf("[SESSION_STATE] Restore skipped because persistence backend is unavailable: %v", err)
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session persistence backend is unavailable"})
	}
	defer func() { _ = body.Close() }()
	if !grant.current(pc, c, stateLoad) {
		return c.NoContent(http.StatusForbidden)
	}
	return c.Stream(http.StatusOK, "application/zstd", body)
}

func (pc *ProvisionerController) Connect(c echo.Context) error {
	var req services.ProvisionerConnectRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if req.SessionID == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "session_id is required"})
	}
	if !pc.authorizedSession(c, req.SessionID) {
		return c.NoContent(http.StatusUnauthorized)
	}
	if err := pc.manager.ConnectProvisioner(c.Request().Context(), req); err != nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "connected"})
}

func (pc *ProvisionerController) GetProvisionRequest(c echo.Context) error {
	if !pc.authorizedSession(c, c.Param("sessionId")) {
		return c.NoContent(http.StatusUnauthorized)
	}
	sessionID := c.Param("sessionId")
	podName := c.QueryParam("pod_name")
	wait := parseWait(c.QueryParam("wait"))
	deadline := time.Now().Add(wait)

	for {
		provisionReq, ok, err := pc.manager.ClaimProvisionRequest(c.Request().Context(), sessionID, podName)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		if ok {
			if provisionReq == nil {
				return c.NoContent(http.StatusConflict)
			}
			grant := provisionSecretGrant{c.Request(), sessionID, provisionReq.RequestID, podName}
			return pc.deliverProvisionSettings(c, grant, provisionReq)
		}
		if wait == 0 || time.Now().After(deadline) {
			return c.NoContent(http.StatusNoContent)
		}
		select {
		case <-c.Request().Context().Done():
			return c.Request().Context().Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (pc *ProvisionerController) UpdateProvisionRequestStatus(c echo.Context) error {
	if !pc.authorizedSession(c, c.Param("sessionId")) {
		return c.NoContent(http.StatusUnauthorized)
	}
	var req services.ProvisionRequestStatusUpdate
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if req.Status == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "status is required"})
	}
	if err := pc.manager.UpdateProvisionRequestStatus(c.Request().Context(), c.Param("sessionId"), c.Param("requestId"), req); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (pc *ProvisionerController) GetNextSessionAllocation(c echo.Context) error {
	if !pc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	wait := parseWait(c.QueryParam("wait"))
	req, ok, err := pc.allocationQueue.NextSessionAllocation(c.Request().Context(), wait)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	if !ok {
		return c.NoContent(http.StatusNoContent)
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, req)
}

func (pc *ProvisionerController) CompleteSessionAllocation(c echo.Context) error {
	if !pc.authorized(c) {
		return c.NoContent(http.StatusUnauthorized)
	}
	var result sessionallocation.AllocationResult
	if err := c.Bind(&result); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if result.Status == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "status is required"})
	}
	result.ManagerID = ""
	allocation, err := pc.allocationQueue.CompleteSessionAllocation(c.Request().Context(), c.Param("sessionId"), result)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	if result.Status == sessionallocation.StatusAssigned && result.AllocatedSessionID != "" && result.AllocatedSessionID != allocation.SessionID && pc.sessionRouteRepo != nil {
		route := &repositories.SessionRoute{
			SessionID:       allocation.SessionID,
			RemoteSessionID: result.AllocatedSessionID,
			StartedAt:       time.Now(),
			Status:          "starting",
		}
		if allocation.Request != nil {
			route.UserID = allocation.Request.UserID
			route.Scope = string(allocation.Request.Scope)
			route.TeamID = allocation.Request.TeamID
			route.Tags = allocation.Request.Tags
			route.AgentType = allocation.Request.AgentType
			route.InitialMessage = allocation.Request.InitialMessage
			route.SettingsName = requestSettingsName(allocation.Request)
			route.AuthorizedSecretIDs = append([]string(nil), allocation.Request.ProfileSecretIDs...)
			route.AuthorizedSecretReferences = append([]entities.ProfileSecretReference(nil), allocation.Request.ProfileSecretReferences...)
		}
		if err := pc.sessionRouteRepo.Save(c.Request().Context(), route); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func requestSettingsName(req *entities.RunServerRequest) string {
	if req == nil {
		return ""
	}
	if req.SettingsTeamID != "" {
		return req.SettingsTeamID
	}
	if req.Scope == entities.ScopeTeam && req.TeamID != "" {
		return req.TeamID
	}
	return req.UserID
}

func (pc *ProvisionerController) GetNextExternalSessionAllocation(c echo.Context) error {
	managerID, _, ok := pc.authorizedExternalManager(c)
	if !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	if snapshot, snapshotErr := pc.externalRuntimeProfileSnapshot(); snapshotErr == nil {
		c.Response().Header().Set("X-AgentAPI-Runtime-Profile-Revision", snapshot.Revision)
		if _, present := c.QueryParams()["profile_revision"]; present && c.QueryParam("profile_revision") != snapshot.Revision {
			return c.NoContent(http.StatusNoContent)
		}
	}
	wait := parseWait(c.QueryParam("wait"))
	req, found, err := pc.allocationQueue.NextExternalSessionAllocation(c.Request().Context(), managerID, wait)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	if !found {
		return c.NoContent(http.StatusNoContent)
	}
	if current, _, valid := pc.authorizedExternalManager(c); !valid || current == "" || current != managerID || req == nil || req.ManagerID != current || req.Status != sessionallocation.StatusAllocating || req.AllocationID == "" || req.Generation <= 0 {
		return c.NoContent(http.StatusConflict)
	}
	if c.QueryParam("metadata_only") == "true" {
		req = allocationMetadata(req)
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, req)
}

func (pc *ProvisionerController) GetExternalSessionManagerRuntimeProfile(c echo.Context) error {
	if _, _, ok := pc.authorizedExternalManager(c); !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	snapshot, err := pc.externalRuntimeProfileSnapshot()
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, snapshot)
}

func allocationMetadata(req *sessionallocation.AllocationRequest) *sessionallocation.AllocationRequest {
	if req == nil {
		return nil
	}
	copyReq := *req
	copyReq.ProvisionSettings = nil
	copyReq.WebhookPayload = nil
	copyReq.Runtime = nil
	copyReq.RuntimeProfile = nil
	if req.Request != nil {
		copyReq.Request = &entities.RunServerRequest{
			UserID:    req.Request.UserID,
			Tags:      req.Request.Tags,
			Teams:     req.Request.Teams,
			Scope:     req.Request.Scope,
			TeamID:    req.Request.TeamID,
			AgentType: req.Request.AgentType,
		}
	}
	return &copyReq
}

func (pc *ProvisionerController) CompleteExternalSessionAllocation(c echo.Context) error {
	managerID, managerSecret, ok := pc.authorizedExternalManager(c)
	if !ok {
		return c.NoContent(http.StatusUnauthorized)
	}
	var result sessionallocation.AllocationResult
	if err := c.Bind(&result); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	if result.Status == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "status is required"})
	}
	if result.Status == sessionallocation.StatusAssigned && result.AllocatedSessionID == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "allocated_session_id is required when status is assigned"})
	}
	result.ManagerID = managerID
	allocation, err := pc.allocationQueue.CompleteExternalSessionAllocation(c.Request().Context(), c.Param("sessionId"), result)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	if result.Status != sessionallocation.StatusAssigned {
		if pc.sessionRouteRepo != nil {
			_ = pc.sessionRouteRepo.Delete(c.Request().Context(), allocation.SessionID)
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	}
	if pc.sessionRouteRepo != nil {
		route, err := pc.sessionRouteRepo.Get(c.Request().Context(), allocation.SessionID)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		if route == nil {
			route = &repositories.SessionRoute{
				SessionID:  allocation.SessionID,
				StartedAt:  time.Now(),
				Status:     "starting",
				HMACSecret: managerSecret,
				ManagerID:  managerID,
			}
		}
		route.ManagerID = managerID
		route.RemoteSessionID = result.AllocatedSessionID
		if route.HMACSecret == "" {
			route.HMACSecret = managerSecret
		}
		if allocation.Request != nil {
			route.UserID = allocation.Request.UserID
			route.Scope = string(allocation.Request.Scope)
			route.TeamID = allocation.Request.TeamID
			route.Tags = allocation.Request.Tags
			route.AgentType = allocation.Request.AgentType
			route.InitialMessage = allocation.Request.InitialMessage
			route.SettingsName = requestSettingsName(allocation.Request)
			route.AuthorizedSecretIDs = append([]string(nil), allocation.Request.ProfileSecretIDs...)
			route.AuthorizedSecretReferences = append([]entities.ProfileSecretReference(nil), allocation.Request.ProfileSecretReferences...)
		}
		if err := pc.sessionRouteRepo.Save(c.Request().Context(), route); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (pc *ProvisionerController) authorized(c echo.Context) bool {
	if pc.manager == nil {
		return false
	}
	h := c.Request().Header.Get("Authorization")
	token, ok := strings.CutPrefix(h, "Bearer ")
	return ok && token != "" && len(c.Request().Header.Values("Authorization")) == 1 && pc.manager.ValidateProvisionerToken(token)
}

func (pc *ProvisionerController) authorizedSession(c echo.Context, sessionID string) bool {
	if pc.manager == nil || sessionID == "" {
		return false
	}
	header := c.Request().Header.Get("Authorization")
	token, ok := strings.CutPrefix(header, "Bearer ")
	return ok && token != "" && len(c.Request().Header.Values("Authorization")) == 1 && pc.manager.ValidateSessionControlToken(sessionID, token)
}

func (pc *ProvisionerController) authorizedExternalManager(c echo.Context) (string, string, bool) {
	if pc.settingsRepo == nil {
		return "", "", false
	}
	token := c.Request().Header.Get("X-Session-Manager-Token")
	if token == "" {
		h := c.Request().Header.Get("Authorization")
		token = strings.TrimPrefix(h, "Bearer ")
		if token == "" || token == h {
			return "", "", false
		}
	}
	settingsList, err := pc.settingsRepo.List(settingsaccess.ManagerIndex(c.Request().Context()))
	if err != nil {
		return "", "", false
	}
	found := ""
	for _, settings := range settingsList {
		for _, manager := range settings.ExternalSessionManagers() {
			if manager.HMACSecret != "" && subtle.ConstantTimeCompare([]byte(manager.HMACSecret), []byte(token)) == 1 {
				if manager.ID == "" || found != "" {
					return "", "", false
				}
				found = manager.ID
			}
		}
	}
	if found != "" {
		return found, token, true
	}
	return "", "", false
}

func parseWait(raw string) time.Duration {
	if raw == "" {
		return 0
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d > 30*time.Second {
			return 30 * time.Second
		}
		return d
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		d := time.Duration(n) * time.Second
		if d > 30*time.Second {
			return 30 * time.Second
		}
		return d
	}
	return 0
}

type provisionSecretGrant struct {
	request                *http.Request
	session, revision, pod string
}

func (pc *ProvisionerController) deliverProvisionSettings(c echo.Context, g provisionSecretGrant, p *services.ProvisionRequest) error {
	if p == nil || g.request == nil || p.Status != "claimed" || g.request != c.Request() || g.request.Context().Err() != nil || g.session != c.Param("sessionId") || g.session != p.SessionID || g.revision == "" || g.revision != p.RequestID || g.pod != p.ClaimedBy || !pc.authorizedSession(c, g.session) {
		return c.NoContent(http.StatusUnauthorized)
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	current, ok := pc.manager.CurrentProvisionClaim(g.request.Context(), g.session, g.revision, g.pod)
	if !ok || current == nil || current.SessionID != g.session || current.RequestID != g.revision || current.ClaimedBy != g.pod || current.Status != "claimed" || g.request.Context().Err() != nil {
		return c.NoContent(http.StatusConflict)
	}
	return c.JSON(http.StatusOK, current)
}
