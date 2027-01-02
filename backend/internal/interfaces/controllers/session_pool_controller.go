package controllers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	sessionallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
	validation "k8s.io/apimachinery/pkg/util/validation"
)

type SessionPoolController struct {
	store    core.Store
	resolver *core.Resolver
	notifier core.AllocationNotifier
	liveness managerLiveness
	routes   portrepos.SessionRouteRepository
	profile  interface {
		ExternalRuntimeProfile() *sessionsettings.RuntimeProfile
	}
	now              func() time.Time
	managerTunnel    ESMControlTunnel
	managedFiles     managedFileSnapshotStore
	stateStore       services.SessionStateStore
	contextTemplates portrepos.SessionContextTemplateRepository
	statusEvents     routeStatusPublisher

	heartbeatMu      sync.Mutex
	activeHeartbeats map[string]struct{}
}

func (c *SessionPoolController) WithSessionStateStore(store services.SessionStateStore) *SessionPoolController {
	c.stateStore = store
	return c
}

func (c *SessionPoolController) WithSessionContextTemplates(repo portrepos.SessionContextTemplateRepository) *SessionPoolController {
	c.contextTemplates = repo
	return c
}

// Snapshots require a live runner credential, never a Manager connection token.
type snapshotUpload struct{}
type snapshotDownload struct{}
type managerSnapshotGrant[Op snapshotUpload | snapshotDownload] struct {
	_                             Op
	request                       *http.Request
	snapshotID                    string
	requestedManagerID, runtimeID string
	assignment                    persistenceAssignment
}

func authorizeManagerSnapshot[Op snapshotUpload | snapshotDownload](c *SessionPoolController, ctx echo.Context) (managerSnapshotGrant[Op], error) {
	var denied managerSnapshotGrant[Op]
	request := ctx.Request()
	route, err := c.persistenceRoute(ctx)
	if err != nil {
		return denied, err
	}
	snapshotID := strings.TrimSpace(ctx.Param("snapshotId"))
	var operation Op
	_, upload := any(operation).(snapshotUpload)
	if upload && !validTemplateSnapshotID(snapshotID) {
		return denied, echo.NewHTTPError(http.StatusBadRequest, "invalid template snapshot ID")
	}
	if !validTemplateSnapshotID(snapshotID) || c.stateStore == nil || c.contextTemplates == nil {
		return denied, echo.NewHTTPError(http.StatusServiceUnavailable, "session persistence is unavailable")
	}
	templateID := route.ContextTemplateID
	if upload {
		templateID = snapshotID
	}
	template, err := c.contextTemplates.Get(request.Context(), templateID)
	if err != nil {
		return denied, echo.NewHTTPError(http.StatusServiceUnavailable, "workspace authorization is unavailable").SetInternal(err)
	}
	missing := echo.NewHTTPError(http.StatusNotFound, "workspace snapshot not found")
	if template == nil || templateID == "" || template.ID != templateID || template.SnapshotID != snapshotID {
		return denied, missing
	}
	sameScope := templateMatchesRouteScope(template, route.SessionRoute)
	if upload {
		if !sameScope || template.SourceSessionID != route.SessionID || template.Status != entities.SessionContextTemplatePreparing {
			return denied, missing
		}
	} else {
		personal := route.UserID != "" && template.AllowsPersonalRestore(entities.ResourceScope(route.Scope), route.TeamID)
		if template.Status != entities.SessionContextTemplateReady || (!sameScope && !personal) {
			return denied, missing
		}
	}
	return managerSnapshotGrant[Op]{request: request, requestedManagerID: ctx.Param("id"), runtimeID: route.SessionID, snapshotID: template.SnapshotID, assignment: route.assignment}, nil
}

func (g managerSnapshotGrant[Op]) matches(ctx echo.Context) bool {
	return g.request != nil && g.request == ctx.Request() && g.request.Context().Err() == nil &&
		g.requestedManagerID == ctx.Param("id") && g.runtimeID == ctx.Param("sessionId") && g.snapshotID == strings.TrimSpace(ctx.Param("snapshotId"))
}

func (c *SessionPoolController) SaveManagerTemplateSnapshot(ctx echo.Context) error {
	grant, err := authorizeManagerSnapshot[snapshotUpload](c, ctx)
	if err != nil {
		return err
	}
	return c.saveTemplateSnapshot(ctx, grant)
}

func (c *SessionPoolController) saveTemplateSnapshot(ctx echo.Context, grant managerSnapshotGrant[snapshotUpload]) error {
	if !grant.matches(ctx) {
		return workspaceAccessDenied()
	}
	body := http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxSessionStateBytes)
	if err := c.stateStore.Save(ctx.Request().Context(), grant.snapshotID, &checkedSnapshotReader{Reader: body, check: func() bool {
		fresh, e := authorizeManagerSnapshot[snapshotUpload](c, ctx)
		return e == nil && fresh == grant
	}}); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session persistence backend is unavailable").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) LoadManagerTemplateSnapshot(ctx echo.Context) error {
	grant, err := authorizeManagerSnapshot[snapshotDownload](c, ctx)
	if err != nil {
		return err
	}
	return c.loadTemplateSnapshot(ctx, grant)
}

func (c *SessionPoolController) loadTemplateSnapshot(ctx echo.Context, grant managerSnapshotGrant[snapshotDownload]) error {
	if !grant.matches(ctx) {
		return workspaceAccessDenied()
	}
	body, err := c.stateStore.Load(ctx.Request().Context(), grant.snapshotID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session persistence backend is unavailable").SetInternal(err)
	}
	defer body.Close()
	if check, e := authorizeManagerSnapshot[snapshotDownload](c, ctx); e != nil || check != grant {
		return workspaceAccessDenied()
	}
	return ctx.Stream(http.StatusOK, "application/zstd", body)
}

type persistenceAssignment struct {
	allocation, registration, runner, manager, pool, runtimeHash string
	session, owner, scope, team, template                        string
	generation                                                   int64
}
type assignedPersistenceRoute struct {
	*portrepos.SessionRoute
	assignment persistenceAssignment
}

func (c *SessionPoolController) persistenceRoute(ctx echo.Context) (*assignedPersistenceRoute, error) {
	req := ctx.Request()
	route, status := AuthorizeSessionRuntimeCredential(ctx, c.routes)
	if status != http.StatusOK || len(req.Header.Values("Authorization")) != 1 || len(ctx.QueryParams()["generation"]) != 1 {
		return nil, echo.NewHTTPError(http.StatusUnauthorized)
	}
	return verifyPersistenceAssignment(ctx, c.store, route, ctx.Param("id"))
}
func verifyPersistenceAssignment(ctx echo.Context, store core.Store, route *portrepos.SessionRoute, managerID string) (*assignedPersistenceRoute, error) {
	req := ctx.Request()
	denied := echo.NewHTTPError(http.StatusForbidden)
	if store == nil || route == nil || route.Transport != portrepos.SessionRouteTransportDirectRuntime || route.SessionID == "" || route.SessionID != ctx.Param("sessionId") || route.ManagerID == "" || route.ManagerID != managerID || route.RemoteSessionID == "" || route.Generation <= 0 || route.Pool == "" || route.DeletionRequestID != "" {
		return nil, denied
	}
	m, err := store.GetManager(req.Context(), route.ManagerID)
	if err != nil || m == nil || !m.Enabled || m.ID != route.ManagerID || verifySessionRunnerToken(m.ConnectionTokenHash, bearerToken(req)) {
		return nil, denied
	}
	a, err := store.GetAllocation(req.Context(), route.SessionID)
	if err != nil || !runtimeAllocationMatches(a, route, time.Now()) || (a.Status != core.AllocationRunning && a.Status != core.AllocationClaimed) {
		return nil, denied
	}
	r, err := store.GetRunner(req.Context(), a.RunnerID)
	if err != nil || !runtimeRegistrationMatches(a, r) || req.Context().Err() != nil {
		return nil, denied
	}
	// Legacy routes do not carry an allocation ID. Pin the live ID even
	// for those routes and never mutate the repository's projection.
	snapshot := *route
	snapshot.AllocationID = a.AllocationID
	return &assignedPersistenceRoute{SessionRoute: &snapshot, assignment: persistenceAssignment{
		allocation: a.AllocationID, registration: a.RunnerRegistration, runner: a.RunnerID,
		manager: a.ManagerID, pool: a.Pool, generation: a.Generation, runtimeHash: a.RuntimeTokenHash,
		session: a.SessionID, owner: route.UserID, scope: route.Scope, team: route.TeamID, template: route.ContextTemplateID,
	}}, nil
}

func templateMatchesRouteScope(template *entities.SessionContextTemplate, route *portrepos.SessionRoute) bool {
	if template == nil || route == nil || string(template.Scope) != route.Scope || template.TeamID != route.TeamID {
		return false
	}
	switch template.Scope {
	case entities.ScopeUser:
		return template.OwnerUserID != "" && template.OwnerUserID == route.UserID
	case entities.ScopeTeam:
		return template.TeamID != ""
	default:
		return false
	}
}

type routeStatusPublisher interface {
	NotifyRouteStatus(portrepos.SessionStatusEvent)
}

func (c *SessionPoolController) WithRouteStatusPublisher(publisher routeStatusPublisher) *SessionPoolController {
	c.statusEvents = publisher
	return c
}

func (c *SessionPoolController) notifyRouteStatus(route *portrepos.SessionRoute) {
	if c.statusEvents == nil || route == nil {
		return
	}
	c.statusEvents.NotifyRouteStatus(portrepos.SessionStatusEvent{SessionID: route.SessionID, Status: route.Status, Timestamp: route.StatusUpdatedAt})
}

func (c *SessionPoolController) WithManagedFileStore(store managedFileSnapshotStore) *SessionPoolController {
	c.managedFiles = store
	return c
}

// SaveManagerManagedFiles persists snapshots relayed by an authenticated ESM
// in the parent-owned application store.
func (c *SessionPoolController) SaveManagerManagedFiles(ctx echo.Context) error {
	route, err := c.persistenceRoute(ctx)
	if err != nil {
		return err
	}
	if c.managedFiles == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable)
	}
	var req struct {
		Owner    string                        `json:"owner"`
		SyncID   string                        `json:"sync_id,omitempty"`
		Files    []sessionsettings.ManagedFile `json:"files"`
		Expected map[string]string             `json:"expected,omitempty"`
	}
	if err := ctx.Bind(&req); err != nil || route.UserID == "" || (req.Owner != "" && req.Owner != route.UserID) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid managed-file snapshot")
	}
	total := 0
	allowed := make(map[string]bool, len(sessionsettings.ManagedFileTypes))
	for _, path := range sessionsettings.ManagedFileTypes {
		allowed[path] = true
	}
	for _, file := range req.Files {
		total += len(file.Content)
		if !allowed[file.Path] || total > maxManagedFileSnapshotBytes {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid managed-file snapshot")
		}
	}
	req.Owner = route.UserID
	current, e := c.persistenceRoute(ctx)
	if e != nil || current.assignment != route.assignment {
		return workspaceAccessDenied()
	}
	bound, ok := auth.CredentialRunnerContext(ctx.Request().Context(), route.ManagerID, current.SessionRoute, ctx.Param("sessionId"), bearerToken(ctx.Request()))
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	if req.SyncID == "" {
		req.Expected = nil
	}
	bound, ok = auth.BindManagedFiles(bound, req.Owner, req.Files, req.Expected)
	if !ok {
		return ctx.NoContent(http.StatusForbidden)
	}
	if req.SyncID != "" {
		conditional, ok := c.managedFiles.(interface {
			SaveFilesIfUnchanged(context.Context, string, []sessionsettings.ManagedFile, map[string]string) error
		})
		if !ok || req.Expected == nil {
			return ctx.NoContent(http.StatusConflict)
		}
		if err := conditional.SaveFilesIfUnchanged(bound, req.Owner, req.Files, req.Expected); err != nil {
			return ctx.NoContent(http.StatusConflict)
		}
		return ctx.NoContent(http.StatusNoContent)
	}
	if err := c.managedFiles.SaveFiles(bound, req.Owner, req.Files); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "managed-file persistence is unavailable")
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) WithManagerTunnel(tunnel ESMControlTunnel) *SessionPoolController {
	c.managerTunnel = tunnel
	return c
}

type managerLiveness interface {
	TouchManager(context.Context, string, string) error
	IsManagerConnected(context.Context, string) (bool, error)
}

type managerScopedSessionRunnerStore interface {
	ListManagerRunners(context.Context, string) ([]*core.Runner, error)
	ListManagerAllocations(context.Context, string) ([]*core.Allocation, error)
}

type pendingSessionRunnerStore interface {
	ListPendingAllocations(context.Context) ([]*core.Allocation, error)
}

const (
	sessionManagerHeartbeatTTL = 90 * time.Second

	// Idle runners continuously long-poll for allocations. Their authenticated
	// polls refresh LastSeen, so records older than this no longer represent a
	// live workload and must not suppress stock-runner reconciliation.
	sessionRunnerHeartbeatTTL = 3 * time.Minute
	// A resume normally recreates its workload within the startup window. After
	// this grace period, a missing workload can safely become resumable again.
	missingResumingRunnerRecoveryDelay = 2 * time.Minute
	// Draining records fence workloads while the manager removes them. Keep the
	// tombstone long enough for delayed registrations to be rejected, then
	// collect it once manager inventory and allocations both confirm it is gone.
	sessionRunnerDrainingRetention = 10 * time.Minute
)

func NewSessionPoolController(store core.Store, routes portrepos.SessionRouteRepository, providers ...interface {
	ExternalRuntimeProfile() *sessionsettings.RuntimeProfile
}) *SessionPoolController {
	c := &SessionPoolController{store: store, resolver: core.NewResolver(store, sessionManagerHeartbeatTTL), routes: routes, now: func() time.Time { return time.Now().UTC() }}
	if len(providers) > 0 {
		c.profile = providers[0]
	}
	return c
}

func (c *SessionPoolController) WithManagerLiveness(liveness managerLiveness) *SessionPoolController {
	c.liveness = liveness
	c.resolver.WithManagerLiveness(liveness)
	return c
}

func (c *SessionPoolController) WithAllocationNotifier(notifier core.AllocationNotifier) *SessionPoolController {
	c.notifier = notifier
	return c
}

func (c *SessionPoolController) GetManagerRuntimeProfile(ctx echo.Context) error {
	_, err := c.authenticateManager(ctx)
	if err != nil {
		return err
	}
	if c.profile == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "runtime profile is unavailable")
	}
	profile := c.profile.ExternalRuntimeProfile()
	if profile == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "runtime profile is unavailable")
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "marshal runtime profile")
	}
	digest := sha256.Sum256(raw)
	return ctx.JSON(http.StatusOK, &sessionallocation.RuntimeProfileSnapshot{Revision: hex.EncodeToString(digest[:]), Profile: profile})
}

// GetManagerVersion returns the release version over the manager-authenticated
// control plane. Managers can migrate from the public health response to this
// endpoint without introducing a separate credential.
func (c *SessionPoolController) GetManagerVersion(ctx echo.Context) error {
	if _, err := c.authenticateManager(ctx); err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]string{"version": buildinfo.Version})
}

type managerRegistrationRequest struct {
	Name   string            `json:"name"`
	Scope  core.ManagerScope `json:"scope"`
	TeamID string            `json:"team_id,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

type managerEnrollRequest struct {
	RegistrationToken string            `json:"registration_token"`
	InstanceID        string            `json:"instance_id"`
	Name              string            `json:"name,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Capabilities      []string          `json:"capabilities,omitempty"`
}

// IssueManagerRegistrationToken creates a pending manager in the unified
// user/team/system ownership model.
func (c *SessionPoolController) IssueManagerRegistrationToken(ctx echo.Context) error {
	var input managerRegistrationRequest
	if err := ctx.Bind(&input); err != nil || strings.TrimSpace(input.Name) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	actor, err := managerActor(ctx, entities.PermissionSessionManagerRegister)
	if err != nil {
		return err
	}
	identity := actor.StorageIdentity()
	if input.Scope == "" {
		input.Scope = core.ManagerScopeUser
	}
	ownerID := identity.UserID
	switch input.Scope {
	case core.ManagerScopeUser:
	case core.ManagerScopeTeam:
		if input.TeamID == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "team_id is required")
		}
		ownerID = input.TeamID
	case core.ManagerScopeSystem:
		if !identity.Admin {
			return echo.NewHTTPError(http.StatusForbidden, "admin permission is required for system scope")
		}
		ownerID = ""
	default:
		return echo.NewHTTPError(http.StatusBadRequest, "scope must be user, team or system")
	}
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create registration token")
	}
	if !core.ValidNativeIsolationLabels(input.Labels) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid native isolation policy")
	}
	manager := &core.Manager{
		Name: input.Name, Scope: input.Scope, OwnerID: ownerID, Labels: input.Labels,
		Enabled: false, RegistrationTokenHash: tokenHash,
		RegistrationExpiresAt: c.now().Add(15 * time.Minute),
	}
	grant, err := grantManager(ctx, entities.PermissionSessionManagerRegister, manager)
	if err != nil || !grant.matches(ctx, entities.PermissionSessionManagerRegister, manager) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	if err := c.store.CreateManager(ctx.Request().Context(), manager); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusCreated, map[string]any{
		"manager": redactManager(manager), "registration_token": token,
		"expires_at": manager.RegistrationExpiresAt,
	})
}

// EnrollManager exchanges a short-lived registration token for the durable
// connection credential used by heartbeat and allocation APIs.
func (c *SessionPoolController) EnrollManager(ctx echo.Context) error {
	var input managerEnrollRequest
	if err := ctx.Bind(&input); err != nil || strings.TrimSpace(input.RegistrationToken) == "" || strings.TrimSpace(input.InstanceID) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "registration_token and instance_id are required")
	}
	managers, err := c.store.ListManagers(ctx.Request().Context())
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	now := c.now()
	for _, manager := range managers {
		if manager.RegistrationTokenHash == "" || !verifySessionRunnerToken(manager.RegistrationTokenHash, input.RegistrationToken) {
			continue
		}
		if manager.RegistrationExpiresAt.IsZero() || !now.Before(manager.RegistrationExpiresAt) {
			return echo.NewHTTPError(http.StatusUnauthorized, "registration token has expired")
		}
		connectionToken, connectionHash, generateErr := newSessionRunnerToken()
		if generateErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to create connection token")
		}
		grant := enrollmentGrant{ctx.Request(), manager.ID, manager.RegistrationTokenHash}
		before := *manager
		manager.ConnectionTokenHash = connectionHash
		manager.RegistrationTokenHash = ""
		manager.RegistrationExpiresAt = time.Time{}
		manager.Enabled = true
		if name := strings.TrimSpace(input.Name); name != "" {
			if len([]rune(name)) > 100 {
				return echo.NewHTTPError(http.StatusBadRequest, "name must be 100 characters or fewer")
			}
			manager.Name = name
		}
		if !core.NativeIsolationMatches(manager.Labels, &core.Manager{Labels: input.Labels}) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid or changed native isolation policy")
		}
		if input.Labels != nil {
			manager.Labels = input.Labels
		}
		manager.Capabilities = input.Capabilities
		if len(manager.Capabilities) == 0 {
			manager.Capabilities = []string{core.CapabilityRunnerClaimV1, core.CapabilityDirectRuntimeV1}
		}
		if !grant.matches(ctx, &before) {
			return managerMissing()
		}
		if err := persistManager(ctx, c.store, &before, manager); err != nil {
			return err
		}
		return ctx.JSON(http.StatusOK, map[string]any{
			"id": manager.ID, "name": manager.Name, "scope": manager.Scope,
			"owner_id": manager.OwnerID, "labels": manager.Labels,
			"instance_id": input.InstanceID, "connection_token": connectionToken,
			"created": true,
		})
	}
	return echo.NewHTTPError(http.StatusUnauthorized, "invalid or already used registration token")
}

func (c *SessionPoolController) ListOwnedManagers(ctx echo.Context) error {
	if _, err := managerActor(ctx, entities.PermissionSessionManagerList); err != nil {
		return err
	}
	managers, err := c.store.ListManagers(ctx.Request().Context())
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	result := make([]*core.Manager, 0, len(managers))
	for _, manager := range managers {
		if grant, err := grantManager(ctx, entities.PermissionSessionManagerList, manager); err == nil && grant.matches(ctx, entities.PermissionSessionManagerList, manager) {
			result = append(result, redactManager(manager))
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_managers": result})
}

func (c *SessionPoolController) GetOwnedManager(ctx echo.Context) error {
	if _, err := managerActor(ctx, entities.PermissionSessionManagerRead); err != nil {
		return err
	}
	manager, err := c.store.GetManager(ctx.Request().Context(), ctx.Param("id"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	grant, err := grantManager(ctx, entities.PermissionSessionManagerRead, manager)
	if err != nil {
		return err
	}
	before := *manager
	if !grant.matches(ctx, entities.PermissionSessionManagerRead, &before) {
		return managerMissing()
	}
	return ctx.JSON(http.StatusOK, redactManager(manager))
}

func (c *SessionPoolController) RotateManagerRegistrationToken(ctx echo.Context) error {
	if _, err := managerActor(ctx, entities.PermissionSessionManagerRotate); err != nil {
		return err
	}
	manager, err := c.store.GetManager(ctx.Request().Context(), ctx.Param("id"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	grant, err := grantManager(ctx, entities.PermissionSessionManagerRotate, manager)
	if err != nil {
		return err
	}
	before := *manager
	manager.ConnectionTokenHash = ""
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create registration token")
	}
	manager.Enabled = false
	manager.RegistrationTokenHash = tokenHash
	manager.RegistrationExpiresAt = c.now().Add(15 * time.Minute)
	if err := c.commitManager(ctx, grant, entities.PermissionSessionManagerRotate, &before, manager); err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]any{
		"manager": redactManager(manager), "registration_token": token,
		"expires_at": manager.RegistrationExpiresAt,
	})
}

func (c *SessionPoolController) PatchOwnedManager(ctx echo.Context) error {
	if _, err := managerActor(ctx, entities.PermissionSessionManagerUpdate); err != nil {
		return err
	}
	manager, err := c.store.GetManager(ctx.Request().Context(), ctx.Param("id"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	grant, err := grantManager(ctx, entities.PermissionSessionManagerUpdate, manager)
	if err != nil {
		return err
	}
	before := *manager
	var patch struct {
		Name         *string           `json:"name,omitempty"`
		Labels       map[string]string `json:"labels,omitempty"`
		Capabilities []string          `json:"capabilities,omitempty"`
		Enabled      *bool             `json:"enabled,omitempty"`
		Draining     *bool             `json:"draining,omitempty"`
	}
	if err := ctx.Bind(&patch); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if patch.Name != nil {
		manager.Name = *patch.Name
	}
	if patch.Labels != nil {
		if !core.ValidNativeIsolationLabels(patch.Labels) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid native isolation policy")
		}
		manager.Labels = patch.Labels
	}
	if patch.Capabilities != nil {
		manager.Capabilities = patch.Capabilities
	}
	if patch.Enabled != nil {
		manager.Enabled = *patch.Enabled
	}
	if patch.Draining != nil {
		manager.Draining = *patch.Draining
	}
	if err := c.commitManager(ctx, grant, entities.PermissionSessionManagerUpdate, &before, manager); err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, redactManager(manager))
}

func (c *SessionPoolController) DeleteOwnedManager(ctx echo.Context) error {
	requestCtx := ctx.Request().Context()
	managerID := ctx.Param("id")
	if _, err := managerActor(ctx, entities.PermissionSessionManagerDelete); err != nil {
		return err
	}
	manager, err := c.store.GetManager(ctx.Request().Context(), ctx.Param("id"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	grant, err := grantManager(ctx, entities.PermissionSessionManagerDelete, manager)
	if err != nil {
		return err
	}
	before := *manager
	runners, err := c.store.ListRunners(requestCtx, "")
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	allocations, err := c.store.ListAllocations(requestCtx, "")
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, runner := range runners {
		if runner.ManagerID == managerID && runnerIsActive(runner) {
			return echo.NewHTTPError(http.StatusConflict, "manager has active runners")
		}
	}
	for _, allocation := range allocations {
		if allocation.ManagerID == managerID && allocationIsActive(allocation) {
			return echo.NewHTTPError(http.StatusConflict, "manager has active allocations")
		}
	}
	suppliers, err := c.store.ListPoolSuppliers(requestCtx)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	if err := c.commitManager(ctx, grant, entities.PermissionSessionManagerDelete, &before, nil); err != nil {
		return err
	}
	for _, runner := range runners {
		if runner.ManagerID == managerID {
			if err := c.store.DeleteRunner(core.WithRunnerFence(requestCtx, runner), runner.ID); err != nil {
				return sessionRunnerStoreError(err)
			}
		}
	}
	for _, supplier := range suppliers {
		if supplier.ManagerID == managerID {
			if err := c.store.DeletePoolSupplier(requestCtx, managerID, supplier.Pool); err != nil {
				return sessionRunnerStoreError(err)
			}
		}
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) supplierManager(ctx echo.Context) (*core.Manager, error) {
	manager, err := c.store.GetManager(ctx.Request().Context(), ctx.Param("id"))
	if err != nil {
		return nil, sessionRunnerStoreError(err)
	}
	if actor, ok := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context()); !ok || manager == nil || manager.ID != ctx.Param("id") || !actor.OwnsPoolManager(manager) {
		return nil, echo.NewHTTPError(http.StatusNotFound, "session manager not found")
	}
	return manager, nil
}

func (c *SessionPoolController) CreatePoolSupplier(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.createPoolSupplier)
}

func (c *SessionPoolController) createPoolSupplier(ctx echo.Context, g poolGrant[poolSupplierCreate]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	manager, err := c.supplierManager(ctx)
	if err != nil {
		return err
	}
	var supplier core.PoolSupplier
	supplier.Enabled = true
	supplier.Weight = 1
	if err := ctx.Bind(&supplier); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if (supplier.Pool != "" && supplier.Pool != g.pool) || (supplier.ManagerID != "" && supplier.ManagerID != g.manager) {
		return poolDenied()
	}
	supplier.Pool = g.pool
	supplier.IdleRunners, supplier.TotalRunners = 0, 0
	supplier.PendingRunners, supplier.PendingIdentityRunners = nil, nil
	if strings.TrimSpace(supplier.Pool) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "pool name is required")
	}
	if problems := validation.IsValidLabelValue(supplier.Pool); len(problems) > 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "pool name must be a valid Kubernetes label value")
	}
	if _, err := c.store.GetLogicalPool(ctx.Request().Context(), supplier.Pool); err != nil {
		return sessionRunnerStoreError(err)
	}
	if supplier.MinIdle < 0 || supplier.MaxRunners < 0 || (supplier.MaxRunners > 0 && supplier.MinIdle > supplier.MaxRunners) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid runner limits")
	}
	if supplier.Weight <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "weight must be greater than zero")
	}
	supplier.ManagerID = manager.ID
	if err := c.store.CreatePoolSupplier(ctx.Request().Context(), &supplier); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusCreated, &supplier)
}

func (c *SessionPoolController) CreateLogicalPool(ctx echo.Context) error {
	var input struct {
		Name    string            `json:"name"`
		Labels  map[string]string `json:"labels,omitempty"`
		Enabled *bool             `json:"enabled,omitempty"`
		TeamID  string            `json:"team_id,omitempty"`
	}
	if err := ctx.Bind(&input); err != nil || strings.TrimSpace(input.Name) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "pool name is required")
	}
	if problems := validation.IsValidLabelValue(input.Name); len(problems) > 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "pool name must be a valid Kubernetes label value")
	}
	return runPoolOperation(c, ctx, input.Name, func(ctx echo.Context, g poolGrant[poolCreate]) error {
		if !g.matches(c, ctx, input.Name) {
			return poolDenied()
		}
		if !g.actor.PoolAdmin() {
			if !g.actor.PoolSubjectAllowed(core.Subject{Type: core.SubjectTeam, ID: input.TeamID}) {
				return echo.NewHTTPError(http.StatusForbidden, "team membership required")
			}
		}
		enabled := true
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		if !core.ValidNativeIsolationLabels(input.Labels) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid native isolation policy")
		}
		pool := core.LogicalPool{Name: input.Name, Labels: input.Labels, Enabled: enabled}
		if err := c.store.CreateLogicalPool(ctx.Request().Context(), &pool); err != nil {
			return sessionRunnerStoreError(err)
		}
		binding := &core.Binding{Pool: pool.Name, SubjectType: core.SubjectUser, SubjectID: g.actor.StorageIdentity().ActorID, Role: core.BindingRoleManageAndUse, Enabled: true}
		if input.TeamID != "" {
			binding.SubjectType, binding.SubjectID = core.SubjectTeam, input.TeamID
		}
		if err := c.store.CreateBinding(ctx.Request().Context(), binding); err != nil {
			_ = c.store.DeleteLogicalPool(ctx.Request().Context(), pool.Name)
			return sessionRunnerStoreError(err)
		}
		return ctx.JSON(http.StatusCreated, &pool)
	})
}

func (c *SessionPoolController) ListPoolSuppliers(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.listPoolSuppliers)
}

func (c *SessionPoolController) listPoolSuppliers(ctx echo.Context, g poolGrant[poolSupplierList]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	suppliers, err := c.store.ListPoolSuppliers(ctx.Request().Context())
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	managerID := ctx.Param("id")
	poolName := ctx.Param("pool")
	result := make([]*core.PoolSupplier, 0)
	for _, supplier := range suppliers {
		if (managerID == "" || supplier.ManagerID == managerID) && (poolName == "" || supplier.Pool == poolName) {
			result = append(result, supplier)
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"pool_suppliers": result})
}

func (c *SessionPoolController) ListPools(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.listPools)
}

func (c *SessionPoolController) listPools(ctx echo.Context, g poolGrant[poolList]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	pools, err := c.store.ListLogicalPools(ctx.Request().Context())
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	if g.actor.PoolAdmin() {
		return ctx.JSON(http.StatusOK, map[string]any{"session_pools": pools})
	}
	result := make([]*core.LogicalPool, 0, len(pools))
	for _, pool := range pools {
		bindings, err := c.store.ListBindings(ctx.Request().Context(), pool.Name)
		if err != nil {
			return sessionRunnerStoreError(err)
		}
		for _, binding := range bindings {
			if binding.Pool == pool.Name && g.actor.PoolBindingVisible(binding) {
				result = append(result, pool)
				break
			}
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_pools": result})
}

func (c *SessionPoolController) PatchLogicalPool(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.patchLogicalPool)
}

func (c *SessionPoolController) patchLogicalPool(ctx echo.Context, g poolGrant[poolUpdate]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	pool, err := c.store.GetLogicalPool(ctx.Request().Context(), ctx.Param("pool"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	var patch struct {
		Labels  map[string]string `json:"labels,omitempty"`
		Enabled *bool             `json:"enabled,omitempty"`
	}
	if err := ctx.Bind(&patch); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if patch.Labels != nil {
		if !core.ValidNativeIsolationLabels(patch.Labels) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid native isolation policy")
		}
		pool.Labels = patch.Labels
	}
	if patch.Enabled != nil {
		pool.Enabled = *patch.Enabled
	}
	if pool.Name != g.pool {
		return poolDenied()
	}
	if err := c.store.UpdateLogicalPool(ctx.Request().Context(), pool); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusOK, pool)
}

func (c *SessionPoolController) DeleteLogicalPool(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.deleteLogicalPool)
}

func (c *SessionPoolController) deleteLogicalPool(ctx echo.Context, g poolGrant[poolDelete]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	requestCtx := ctx.Request().Context()
	poolName := ctx.Param("pool")
	if _, err := c.store.GetLogicalPool(requestCtx, poolName); err != nil {
		return sessionRunnerStoreError(err)
	}
	runners, err := c.store.ListRunners(requestCtx, poolName)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	allocations, err := c.store.ListAllocations(requestCtx, poolName)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, runner := range runners {
		if runnerIsActive(runner) {
			return echo.NewHTTPError(http.StatusConflict, "pool has active runners")
		}
	}
	for _, allocation := range allocations {
		if allocationIsActive(allocation) {
			return echo.NewHTTPError(http.StatusConflict, "pool has active allocations")
		}
	}
	suppliers, err := c.store.ListPoolSuppliers(requestCtx)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	bindings, err := c.store.ListBindings(requestCtx, poolName)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, allocation := range allocations {
		if allocation.Pool != g.pool {
			return poolDenied()
		}
		if err := c.store.DeleteAllocation(core.WithCancellation(requestCtx, allocation), allocation.SessionID); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	for _, runner := range runners {
		if runner.Pool != g.pool {
			return poolDenied()
		}
		if err := c.store.DeleteRunner(core.WithRunnerFence(requestCtx, runner), runner.ID); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	for _, supplier := range suppliers {
		if supplier.Pool == poolName {
			if err := c.store.DeletePoolSupplier(requestCtx, supplier.ManagerID, poolName); err != nil {
				return sessionRunnerStoreError(err)
			}
		}
	}
	for _, binding := range bindings {
		if binding.Pool != g.pool {
			return poolDenied()
		}
		if err := c.store.DeleteBinding(requestCtx, binding.ID); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	if err := c.store.DeleteLogicalPool(requestCtx, poolName); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) PatchPoolSupplier(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.patchPoolSupplier)
}

func (c *SessionPoolController) patchPoolSupplier(ctx echo.Context, g poolGrant[poolSupplierUpdate]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	if _, err := c.supplierManager(ctx); err != nil {
		return err
	}
	pool, err := c.store.GetPoolSupplier(ctx.Request().Context(), ctx.Param("id"), ctx.Param("pool"))
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	var patch struct {
		Labels     map[string]string `json:"labels,omitempty"`
		MinIdle    *int              `json:"min_idle,omitempty"`
		MaxRunners *int              `json:"max_runners,omitempty"`
		Weight     *int              `json:"weight,omitempty"`
		Enabled    *bool             `json:"enabled,omitempty"`
		Draining   *bool             `json:"draining,omitempty"`
	}
	if err := ctx.Bind(&patch); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if patch.Labels != nil {
		pool.Labels = patch.Labels
	}
	if patch.MinIdle != nil {
		pool.MinIdle = *patch.MinIdle
	}
	if patch.MaxRunners != nil {
		pool.MaxRunners = *patch.MaxRunners
	}
	if patch.Weight != nil {
		pool.Weight = *patch.Weight
	}
	if patch.Enabled != nil {
		pool.Enabled = *patch.Enabled
	}
	if patch.Draining != nil {
		pool.Draining = *patch.Draining
	}
	if pool.MinIdle < 0 || pool.MaxRunners < 0 || (pool.MaxRunners > 0 && pool.MinIdle > pool.MaxRunners) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid runner limits")
	}
	if pool.Weight <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "weight must be greater than zero")
	}
	if pool.Pool != g.pool || pool.ManagerID != g.manager {
		return poolDenied()
	}
	if err := c.store.UpdatePoolSupplier(ctx.Request().Context(), pool); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusOK, pool)
}

func (c *SessionPoolController) DeletePoolSupplier(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.deletePoolSupplier)
}

func (c *SessionPoolController) deletePoolSupplier(ctx echo.Context, g poolGrant[poolSupplierDelete]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	if _, err := c.supplierManager(ctx); err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	managerID, poolName := ctx.Param("id"), ctx.Param("pool")
	if _, err := c.store.GetPoolSupplier(requestCtx, managerID, poolName); err != nil {
		return sessionRunnerStoreError(err)
	}
	runners, err := c.store.ListRunners(requestCtx, poolName)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, runner := range runners {
		if runner.ManagerID == managerID && runnerIsActive(runner) {
			return echo.NewHTTPError(http.StatusConflict, "pool supplier has active runners")
		}
	}
	for _, runner := range runners {
		if runner.ManagerID == managerID {
			if runner.Pool != g.pool {
				return poolDenied()
			}
			if err := c.store.DeleteRunner(core.WithRunnerFence(requestCtx, runner), runner.ID); err != nil {
				return sessionRunnerStoreError(err)
			}
		}
	}
	if err := c.store.DeletePoolSupplier(requestCtx, managerID, poolName); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func runnerIsActive(runner *core.Runner) bool {
	return runner.Status == core.RunnerRunning || runner.Status == core.RunnerClaiming
}

func allocationIsActive(allocation *core.Allocation) bool {
	return allocation.Status == core.AllocationLeased ||
		allocation.Status == core.AllocationClaimed ||
		allocation.Status == core.AllocationRunning
}

func (c *SessionPoolController) CreateBinding(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.createBinding)
}

func (c *SessionPoolController) createBinding(ctx echo.Context, g poolGrant[poolBindingCreate]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	var binding core.Binding
	binding.Enabled = true
	binding.Weight = 1
	if err := ctx.Bind(&binding); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if binding.Pool != "" && binding.Pool != g.pool {
		return poolDenied()
	}
	binding.GlobalOverride = !g.manage
	binding.Pool = g.pool
	if len(binding.Roles) > 0 {
		binding.Role = ""
	} else if binding.Role == "" {
		binding.Role = core.BindingRoleUse
	}
	binding.NormalizeRoles()
	if err := validatePoolBindingSubject(binding.SubjectType, binding.SubjectID); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := validatePoolBindingRole(binding.SubjectType, &binding); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if binding.MaxConcurrent < 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "max_concurrent must be non-negative")
	}
	if binding.Weight <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "weight must be positive")
	}
	if err := c.ensureLogicalPoolExists(ctx.Request().Context(), binding.Pool); err != nil {
		return sessionRunnerStoreError(err)
	}
	if !g.manage {
		if binding.Role != core.BindingRoleUse || !g.actor.PoolBindingVisible(&binding) || binding.SubjectType == core.SubjectAll {
			return echo.NewHTTPError(http.StatusForbidden, "pool manage binding required")
		}
		bindings, listErr := c.store.ListBindings(ctx.Request().Context(), binding.Pool)
		if listErr != nil {
			return sessionRunnerStoreError(listErr)
		}
		var globalUse *core.Binding
		for _, candidate := range bindings {
			if candidate.Pool == g.pool && candidate.Enabled && candidate.Role == core.BindingRoleUse && candidate.SubjectType == core.SubjectAll && candidate.SubjectID == "" {
				globalUse = candidate
				break
			}
		}
		if globalUse == nil {
			return echo.NewHTTPError(http.StatusForbidden, "pool manage binding required")
		}
		// Self-service bindings may narrow a global grant, but must not override
		// its scheduling policy or quota.
		binding.Weight = globalUse.Weight
		binding.MaxConcurrent = globalUse.MaxConcurrent
		binding.ExplicitOnly = globalUse.ExplicitOnly
	}
	if err := c.store.CreateBinding(ctx.Request().Context(), &binding); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusCreated, &binding)
}

func (c *SessionPoolController) DeleteBinding(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.deleteBinding)
}

func (c *SessionPoolController) deleteBinding(ctx echo.Context, g poolGrant[poolBindingDelete]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	pool := ctx.Param("pool")
	bindings, err := c.store.ListBindings(ctx.Request().Context(), pool)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	found := false
	var target *core.Binding
	for _, binding := range bindings {
		if binding.Pool == g.pool && binding.ID == g.binding {
			found = true
			target = binding
		}
	}
	if !found {
		return echo.NewHTTPError(http.StatusNotFound, "binding not found")
	}
	if target.Enabled && target.GrantsManage() && !hasOtherEnabledManageBinding(bindings, target.ID) {
		return echo.NewHTTPError(http.StatusConflict, "cannot remove the last enabled manage binding")
	}
	if err := c.store.DeleteBinding(ctx.Request().Context(), ctx.Param("bindingId")); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) ListBindings(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.listBindings)
}

func (c *SessionPoolController) listBindings(ctx echo.Context, g poolGrant[poolBindingList]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	pool := ctx.Param("pool")
	bindings, err := c.store.ListBindings(ctx.Request().Context(), pool)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, b := range bindings {
		if b == nil || b.Pool != g.pool {
			return poolDenied()
		}
	}
	if !g.manage {
		visible := make([]*core.Binding, 0, len(bindings))
		for _, binding := range bindings {
			if g.actor.PoolBindingVisible(binding) && (binding.SubjectType != core.SubjectAll || binding.Enabled) {
				visible = append(visible, binding)
			}
		}
		if len(visible) == 0 {
			return echo.NewHTTPError(http.StatusForbidden, "pool use or manage binding required")
		}
		bindings = visible
	}
	return ctx.JSON(http.StatusOK, map[string]any{"pool_bindings": bindings})
}

func (c *SessionPoolController) PatchBinding(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.patchBinding)
}

func (c *SessionPoolController) patchBinding(ctx echo.Context, g poolGrant[poolBindingUpdate]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	pool := ctx.Param("pool")
	bindings, err := c.store.ListBindings(ctx.Request().Context(), pool)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	var binding *core.Binding
	for _, candidate := range bindings {
		if candidate.Pool == g.pool && candidate.ID == g.binding {
			binding = candidate
			break
		}
	}
	if binding == nil {
		return echo.NewHTTPError(http.StatusNotFound, "binding not found")
	}
	wasEnabledManage := binding.Enabled && binding.GrantsManage()
	var patch struct {
		Role          *core.BindingRole   `json:"role,omitempty"`
		Roles         *[]core.BindingRole `json:"roles,omitempty"`
		Enabled       *bool               `json:"enabled,omitempty"`
		Weight        *int                `json:"weight,omitempty"`
		MaxConcurrent *int                `json:"max_concurrent,omitempty"`
	}
	if err := ctx.Bind(&patch); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	if !g.manage {
		if binding.Role != core.BindingRoleUse || binding.SubjectType == core.SubjectAll || !g.actor.PoolBindingVisible(binding) {
			return echo.NewHTTPError(http.StatusForbidden, "pool manage binding required")
		}
		if patch.Enabled == nil || patch.Role != nil || patch.Roles != nil || patch.Weight != nil || patch.MaxConcurrent != nil {
			return echo.NewHTTPError(http.StatusForbidden, "use binding may only change enabled")
		}
	}
	if g.manage && (patch.Role != nil || patch.Roles != nil) {
		binding.GlobalOverride = false
	}
	if patch.Role != nil {
		binding.Role = *patch.Role
		binding.Roles = nil
	}
	if patch.Roles != nil {
		binding.Roles = *patch.Roles
		binding.Role = ""
		binding.NormalizeRoles()
	}
	if patch.Enabled != nil {
		binding.Enabled = *patch.Enabled
	}
	if patch.Weight != nil {
		if *patch.Weight <= 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "weight must be positive")
		}
		binding.Weight = *patch.Weight
	}
	if patch.MaxConcurrent != nil {
		if *patch.MaxConcurrent < 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "max_concurrent must be non-negative")
		}
		binding.MaxConcurrent = *patch.MaxConcurrent
	}
	if err := validatePoolBindingRole(binding.SubjectType, binding); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if wasEnabledManage && (!binding.GrantsManage() || !binding.Enabled) {
		if !hasOtherEnabledManageBinding(bindings, binding.ID) {
			return echo.NewHTTPError(http.StatusConflict, "cannot remove the last enabled manage binding")
		}
	}
	if err := c.store.UpdateBinding(ctx.Request().Context(), binding); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusOK, binding)
}

func hasOtherEnabledManageBinding(bindings []*core.Binding, bindingID string) bool {
	for _, binding := range bindings {
		if binding.ID != bindingID && binding.Enabled && binding.GrantsManage() {
			return true
		}
	}
	return false
}

func (c *SessionPoolController) ListAvailablePools(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.listAvailablePools)
}

func (c *SessionPoolController) listAvailablePools(ctx echo.Context, g poolGrant[poolAvailable]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	subject := core.Subject{Type: core.SubjectUser, ID: g.actor.StorageIdentity().UserID}
	if team, only := g.actor.AuditTeam(); only {
		subject = core.Subject{Type: core.SubjectTeam, ID: team}
	}
	if team := strings.TrimSpace(g.team); team != "" {
		subject = core.Subject{Type: core.SubjectTeam, ID: team}
	}
	if !g.actor.CanSelectPoolSubject(subject) {
		return poolDenied()
	}
	pools, err := c.resolver.AvailablePools(ctx.Request().Context(), subject)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_pools": pools})
}

type runnerRegisterRequest struct {
	RunnerID         string                       `json:"runner_id"`
	Pool             string                       `json:"pool"`
	PodName          string                       `json:"pod_name,omitempty"`
	Namespace        string                       `json:"namespace,omitempty"`
	Capabilities     map[string]string            `json:"capabilities,omitempty"`
	WorkloadIdentity *core.WorkloadIdentityRunner `json:"workload_identity,omitempty"`
}

func (c *SessionPoolController) RegisterRunner(ctx echo.Context) error {
	managerID := ctx.Request().Header.Get("X-Session-Manager-ID")
	manager, err := c.store.GetManager(ctx.Request().Context(), managerID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "manager registration unavailable").SetInternal(err)
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid manager")
	}
	if managerID == "" || manager.ID != managerID || !manager.Enabled || manager.Draining || !verifySessionRunnerToken(manager.ConnectionTokenHash, bearerToken(ctx.Request())) {
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid manager token")
	}
	var input runnerRegisterRequest
	if err := ctx.Bind(&input); err != nil || input.Pool == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "pool is required")
	}
	pool, err := c.store.GetPoolSupplier(ctx.Request().Context(), manager.ID, input.Pool)
	if err != nil || !pool.Enabled || pool.Draining {
		return echo.NewHTTPError(http.StatusForbidden, "pool is unavailable")
	}
	token, tokenHash, err := newSessionRunnerToken()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create runner token")
	}
	runner := &core.Runner{ID: input.RunnerID, ManagerID: manager.ID, Pool: pool.Pool, Capabilities: input.Capabilities, WorkloadIdentity: input.WorkloadIdentity, TokenHash: tokenHash, Status: core.RunnerIdle, PodName: input.PodName, Namespace: input.Namespace}
	if runner.ID == "" {
		runner.ID = uuid.NewString()
	}
	grant := runnerServiceGrant[registerRunnerOp]{request: ctx.Request(), identity: core.IdentityOf(runner), managerCredential: manager.ConnectionTokenHash}
	if err := c.createGrantedRunner(ctx.Request(), grant, runner); err != nil {
		return sessionRunnerStoreError(err)
	}
	copy := *runner
	copy.TokenHash = ""
	return ctx.JSON(http.StatusCreated, map[string]any{"runner": &copy, "runner_token": token})
}

func (c *SessionPoolController) ClaimRunnerAllocation(ctx echo.Context) error {
	return observeHeartbeat(ctx, "controllers.SessionPoolController.ClaimRunnerAllocation", heartbeat.RunnerPoll, ctx.Request().Header.Get("X-Session-Runner-ID"), func(stage *string) error {
		return c.claimRunnerAllocation(ctx, stage)
	})
}

func (c *SessionPoolController) claimRunnerAllocation(ctx echo.Context, stage *string) error {
	*stage = "authenticate_runner"
	runner, err := c.authenticateRunner(ctx)
	if err != nil {
		return err
	}
	*stage = "load_manager"
	manager, err := c.store.GetManager(ctx.Request().Context(), runner.ManagerID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager is unavailable")
	}
	*stage = "check_manager_liveness"
	available := core.ManagerAvailable(manager, sessionManagerHeartbeatTTL, c.now())
	if c.liveness != nil {
		available, err = core.AllocationReady(ctx.Request().Context(), c.liveness, manager.ID)
	}
	if err == nil && !available {
		*stage = "manager_heartbeat_stale"
		if c.liveness == nil && (!manager.Enabled || manager.Draining) {
			*stage = "manager_disabled_or_draining"
		}
	}
	if err != nil || !available {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager heartbeat is stale")
	}
	*stage = "poll_allocation"
	wait := parseRunnerWait(ctx.QueryParam("wait"))
	deadline := c.now().Add(wait)
	var notifications <-chan struct{}
	if wait > 0 && c.notifier != nil {
		var subscribeErr error
		var cancelSubscription func()
		notifications, cancelSubscription, subscribeErr = c.notifier.Subscribe(ctx.Request().Context(), runner.Pool)
		if subscribeErr != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "allocation notifications are unavailable").SetInternal(subscribeErr)
		}
		defer cancelSubscription()
	}
	claim := c.store.ClaimNext
	if runner.WorkloadIdentity != nil {
		authorizedStore, ok := c.store.(interface {
			ClaimNextAuthorized(context.Context, string, string, time.Duration, func(context.Context, core.WorkloadIdentityGrant) (bool, error)) (*core.Allocation, bool, error)
		})
		if !ok || c.managerTunnel == nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "workload identity authorization is unavailable")
		}
		claim = func(requestCtx context.Context, pool, runnerID string, lease time.Duration) (*core.Allocation, bool, error) {
			return authorizedStore.ClaimNextAuthorized(requestCtx, pool, runnerID, lease, func(checkCtx context.Context, grant core.WorkloadIdentityGrant) (bool, error) {
				return c.authorizeWorkloadIdentityGrant(checkCtx, grant)
			})
		}
	}
	poll := runnerServiceGrant[pollRunnerOp]{request: ctx.Request(), identity: core.IdentityOf(runner), managerCredential: manager.ConnectionTokenHash}
	for {
		var allocation *core.Allocation
		var found bool
		claimErr := c.withRunnerPool(ctx.Request().Context(), runner.Pool, func(check context.Context) error {
			*stage = "validate_poll_runner"
			current, err := c.store.GetRunner(check, runner.ID)
			if err != nil || !poll.matches(ctx.Request(), current) {
				return core.ErrUnauthorized
			}
			*stage = "validate_poll_supply"
			owner, err := c.store.GetManager(check, current.ManagerID)
			if err != nil || owner == nil {
				*stage = "poll_manager_lookup_failed"
				return core.ErrUnauthorized
			}
			if owner.ConnectionTokenHash != poll.managerCredential {
				*stage = "poll_manager_credential_changed"
				return core.ErrUnauthorized
			}
			if reason, err := c.runnerSupplyDecision(check, current, owner, true, nil); err != nil {
				*stage = reason
				return core.ErrUnauthorized
			}
			*stage = "poll_allocation"
			if current.Status == core.RunnerClaiming {
				*stage = "retry_allocation"
			}
			allocation, found, err = claim(core.WithRunnerClaim(core.WithRunnerFence(check, current), current), runner.Pool, runner.ID, 45*time.Second)
			return err
		})
		if claimErr != nil {
			return sessionRunnerStoreError(claimErr)
		}
		if found {
			*stage = "prepare_claim_route"
			if err := c.prepareClaimRoute(ctx.Request().Context(), allocation, runner); err != nil {
				return sessionRunnerStoreError(err)
			}
			*stage = "deliver_runner_settings"
			grant := runnerSecretGrant{managerCredential: poll.managerCredential, request: ctx.Request(), id: allocation.AllocationID, session: allocation.SessionID, generation: allocation.Generation, lease: allocation.LeaseID, runner: runner.ID, manager: runner.ManagerID, pool: runner.Pool}
			return c.deliverRunnerSettings(ctx, grant)
		}
		if wait <= 0 || c.now().After(deadline) {
			return ctx.NoContent(http.StatusNoContent)
		}
		remaining := deadline.Sub(c.now())
		if remaining <= 0 {
			return ctx.NoContent(http.StatusNoContent)
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Request().Context().Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Request().Context().Err()
		case <-timer.C:
			return ctx.NoContent(http.StatusNoContent)
		case _, ok := <-notifications:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			if !ok {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "allocation notifications are unavailable")
			}
		}
	}
}

func (c *SessionPoolController) AckRunnerAllocation(ctx echo.Context) error {
	return c.finishRunnerAllocation(ctx, core.AllocationClaimed)
}
func (c *SessionPoolController) FailRunnerAllocation(ctx echo.Context) error {
	return c.finishRunnerAllocation(ctx, core.AllocationPending)
}
func (c *SessionPoolController) finishRunnerAllocation(ctx echo.Context, status core.AllocationStatus) error {
	runner, err := c.authenticateRunner(ctx)
	if err != nil {
		return err
	}
	var input struct {
		LeaseID      string `json:"lease_id"`
		AllocationID string `json:"allocation_id"`
		Generation   int64  `json:"generation"`
	}
	if err := ctx.Bind(&input); err != nil || input.LeaseID == "" || input.AllocationID == "" || input.Generation <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "allocation_id, generation and lease_id are required")
	}
	session := ctx.Param("sessionId")
	grant := core.WithRunnerResult(ctx.Request().Context(), runner, status, session, input.AllocationID, input.LeaseID, input.Generation)
	commit := c.store.Acknowledge
	if status == core.AllocationPending {
		commit = c.store.Fail
	}
	var a *core.Allocation
	err = c.withRunnerPool(grant, runner.Pool, func(locked context.Context) error {
		current, err := c.store.GetRunner(locked, runner.ID)
		if err != nil || core.IdentityOf(current) != core.IdentityOf(runner) {
			return core.ErrUnauthorized
		}
		manager, err := c.store.GetManager(locked, current.ManagerID)
		if err != nil || !c.runnerSupply(locked, current, manager.ConnectionTokenHash, false) {
			return core.ErrUnauthorized
		}
		a, err = commit(core.WithRunnerFence(locked, current), session, runner.ID, input.LeaseID)
		return err
	})
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	if a.Status == core.AllocationFailed {
		log.Printf("[SESSION_RUNNER] session %s failed to start after %d attempts (manager=%s runner=%s)", session, a.Attempts, runner.ManagerID, runner.ID)
		if c.routes != nil {
			route, err := freshSessionRoute(ctx.Request().Context(), c.routes, session)
			if err != nil {
				return err
			}
			if next := failedStartRoute(route, a, c.now()); next != nil {
				if err := c.routes.Save(ctx.Request().Context(), next); err != nil {
					return err
				}
				c.notifyRouteStatus(next)
			}
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_id": a.SessionID, "status": a.Status, "generation": a.Generation, "allocation_id": a.AllocationID})
}

const (
	managerHeartbeatTimeout        = 8 * time.Second
	maxConcurrentManagerHeartbeats = 32
)

func (c *SessionPoolController) HeartbeatManager(ctx echo.Context) error {
	id := ctx.Param("id")
	requestCtx, cancel := context.WithTimeout(ctx.Request().Context(), managerHeartbeatTimeout)
	defer cancel()
	ctx.SetRequest(ctx.Request().WithContext(requestCtx))
	return observeHeartbeat(ctx, "controllers.SessionPoolController.HeartbeatManager", heartbeat.Manager, id, func(stage *string) error {
		// New managers advertise Kubernetes readiness independently of inventory.
		// Even a previous reconciliation stuck in a store must not block this lease.
		if value := ctx.Request().Header.Get(heartbeat.ReadyHeader); value != "" && ctx.Request().Header.Get(heartbeat.SnapshotHeader) != "true" {
			*stage = "authenticate_manager"
			manager, err := c.authenticateManager(ctx)
			if err != nil {
				return err
			}
			*stage = "persist_manager_liveness"
			if err = c.recordManagerHeartbeat(ctx.Request().Context(), manager, value == "true"); err != nil {
				return err
			}
		}
		*stage = "admit_heartbeat"
		if !c.admitManagerHeartbeat(id) {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager heartbeat is busy")
		}
		// A store operation can outlive cancellation. Keep the slot until all
		// work has returned so retries cannot accumulate behind that operation.
		defer func() {
			c.heartbeatMu.Lock()
			delete(c.activeHeartbeats, id)
			c.heartbeatMu.Unlock()
		}()
		err := c.heartbeatManager(ctx, stage)
		if errors.Is(requestCtx.Err(), context.DeadlineExceeded) && !ctx.Response().Committed {
			return echo.NewHTTPError(http.StatusGatewayTimeout, "session manager heartbeat timed out").SetInternal(requestCtx.Err())
		}
		return err
	})
}

func (c *SessionPoolController) admitManagerHeartbeat(id string) bool {
	c.heartbeatMu.Lock()
	defer c.heartbeatMu.Unlock()
	if _, active := c.activeHeartbeats[id]; active || len(c.activeHeartbeats) >= maxConcurrentManagerHeartbeats {
		return false
	}
	if c.activeHeartbeats == nil {
		c.activeHeartbeats = make(map[string]struct{})
	}
	c.activeHeartbeats[id] = struct{}{}
	return true
}

func observeHeartbeat(ctx echo.Context, operation, kind, id string, run func(*string) error) error {
	started := time.Now()
	requestID := heartbeat.RequestID(ctx.Request())
	if requestID != "" {
		ctx.Response().Header().Set(heartbeat.RequestIDHeader, requestID)
	}
	stage := ""
	return telemetry.LoggedOperationErr(ctx.Request().Context(), operation, func(requestCtx context.Context) error {
		ctx.SetRequest(ctx.Request().WithContext(requestCtx))
		err := run(&stage)
		telemetry.SetAttributes(requestCtx, telemetry.String("heartbeat.stage", stage))
		status := ctx.Response().Status
		var httpErr *echo.HTTPError
		if errors.As(err, &httpErr) {
			status = httpErr.Code
		} else if err != nil {
			status = http.StatusInternalServerError
		}
		telemetry.SetAttributes(requestCtx, telemetry.Int64("http.response.status_code", int64(status)))
		if status >= 400 {
			slog.Warn("heartbeat receive failed", "kind", kind, "target_id", id, "heartbeat_id", requestID,
				"stage", stage, "http_status", status, "duration_ms", time.Since(started).Milliseconds(),
				"trace_id", trace.SpanContextFromContext(requestCtx).TraceID().String(), "request_context_error", requestCtx.Err())
		}
		return err
	}, telemetry.String("heartbeat.request_id", requestID), telemetry.String("heartbeat.target_id", id))
}

func (c *SessionPoolController) heartbeatManager(ctx echo.Context, stage *string) error {
	*stage = "authenticate_manager"
	manager, err := c.authenticateManager(ctx)
	if err != nil {
		return err
	}
	requestCtx := ctx.Request().Context()
	telemetry.SetAttributes(requestCtx, telemetry.String("session_manager.id", manager.ID))
	if err := requestCtx.Err(); err != nil {
		return err
	}
	snapshot := ctx.Request().Header.Get(heartbeat.SnapshotHeader) == "true"
	*stage = "decode_inventory"
	var inventory struct {
		ResumeObservations map[string]core.ResumeProbe `json:"resume_observations"`
		LocalRunnerIDs     *[]string                   `json:"local_runner_ids"`
		SessionStatuses    map[string]string           `json:"session_statuses"`
	}
	if !snapshot && ctx.Request().Body != nil && ctx.Request().Body != http.NoBody {
		if err := ctx.Bind(&inventory); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid heartbeat request")
		}
	}
	if _, err = c.authenticateManager(ctx); err != nil {
		return err
	}
	// An inventory is a snapshot, not a deletion acknowledgement. In particular,
	// never erase a leased allocation: its expiry is what permits recovery.
	localRunners := make(map[string]bool)
	if inventory.LocalRunnerIDs != nil {
		for _, id := range *inventory.LocalRunnerIDs {
			localRunners[id] = true
		}
	}
	var (
		runners            []*core.Runner
		managerAllocations []*core.Allocation
		pendingAllocations []*core.Allocation
		pools              []*core.PoolSupplier
		logicalPools       []*core.LogicalPool
	)
	*stage = "load_inventory"
	if err := requestCtx.Err(); err != nil {
		return err
	}
	loads, loadCtx := errgroup.WithContext(requestCtx)
	loads.Go(func() error {
		var loadErr error
		runners, loadErr = telemetry.LoggedOperation(loadCtx, "session_pool.heartbeat.list_runners", func(operationCtx context.Context) ([]*core.Runner, error) {
			return c.listManagerRunners(operationCtx, manager.ID)
		}, telemetry.String("session_manager.id", manager.ID))
		return loadErr
	})
	loads.Go(func() error {
		var loadErr error
		managerAllocations, loadErr = telemetry.LoggedOperation(loadCtx, "session_pool.heartbeat.list_manager_allocations", func(operationCtx context.Context) ([]*core.Allocation, error) {
			return c.listManagerAllocations(operationCtx, manager.ID)
		}, telemetry.String("session_manager.id", manager.ID))
		return loadErr
	})
	loads.Go(func() error {
		var loadErr error
		pendingAllocations, loadErr = telemetry.LoggedOperation(loadCtx, "session_pool.heartbeat.list_pending_allocations", func(operationCtx context.Context) ([]*core.Allocation, error) {
			if pending, ok := c.store.(pendingSessionRunnerStore); ok {
				return pending.ListPendingAllocations(operationCtx)
			}
			allocations, listErr := c.store.ListAllocations(operationCtx, "")
			if listErr != nil {
				return nil, listErr
			}
			result := make([]*core.Allocation, 0)
			for _, allocation := range allocations {
				if allocation.Status == core.AllocationPending {
					result = append(result, allocation)
				}
			}
			return result, nil
		}, telemetry.String("session_manager.id", manager.ID))
		return loadErr
	})
	loads.Go(func() error {
		var loadErr error
		pools, loadErr = telemetry.LoggedOperation(loadCtx, "session_pool.heartbeat.list_pool_suppliers", func(operationCtx context.Context) ([]*core.PoolSupplier, error) {
			return c.store.ListPoolSuppliers(operationCtx)
		}, telemetry.String("session_manager.id", manager.ID))
		return loadErr
	})
	loads.Go(func() error {
		var loadErr error
		logicalPools, loadErr = telemetry.LoggedOperation(loadCtx, "session_pool.heartbeat.list_logical_pools", func(operationCtx context.Context) ([]*core.LogicalPool, error) {
			return c.store.ListLogicalPools(operationCtx)
		}, telemetry.String("session_manager.id", manager.ID))
		return loadErr
	})
	if err := loads.Wait(); err != nil {
		return sessionRunnerStoreError(err)
	}
	if err := requestCtx.Err(); err != nil {
		return err
	}
	*stage = "reconcile_runner_inventory"
	if inventory.LocalRunnerIDs != nil {
		runners, managerAllocations, err = c.reconcileMissingManagerRunnersWith(requestCtx, manager.ID, *inventory.LocalRunnerIDs, runners, managerAllocations)
		if err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	*stage = "reconcile_session_routes"
	var managerRoutes []*portrepos.SessionRoute
	if c.routes != nil && (len(inventory.SessionStatuses) > 0 || len(inventory.ResumeObservations) > 0 || len(localRunners) > 0) {
		managerRoutes, err = c.routes.List(requestCtx, "")
		if err != nil {
			return sessionRunnerStoreError(err)
		}
		if err := c.reconcileManagerSessionStatusesWithRoutes(requestCtx, manager.ID, inventory.SessionStatuses, managerRoutes); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	var resumeProbes map[string]core.ResumeProbe
	if !snapshot && len(localRunners) > 0 {
		// Keep optional checkpoint and control lookups inside a small shared
		// budget. The next heartbeat can retry an incomplete observation.
		probeCtx, cancel := context.WithTimeout(requestCtx, time.Second)
		resumeProbes = c.reconcileResumes(probeCtx, manager.ID, managerRoutes, managerAllocations, localRunners, inventory.ResumeObservations)
		cancel()
	}
	orphanedSessionIDs, err := c.orphanedManagerSessionIDsWithRoutes(requestCtx, manager.ID, inventory.SessionStatuses, managerRoutes, managerAllocations)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	logicalPoolEnabled := make(map[string]bool, len(logicalPools))
	for _, pool := range logicalPools {
		logicalPoolEnabled[pool.Name] = pool.Enabled
	}
	owned := make([]*core.PoolSupplier, 0)
	registeredRunnerIDs := make([]string, 0)
	allocatedRunnerIDs := make([]string, 0)
	protectedRunners := make(map[string]bool)
	allocatedRunnerPolicies := make(map[string]sessionsettings.SessionMeta)
	runnersByPool := make(map[string][]*core.Runner)
	for _, runner := range runners {
		runnersByPool[runner.Pool] = append(runnersByPool[runner.Pool], runner)
	}
	allocationsByPool := make(map[string][]*core.Allocation)
	for _, allocation := range managerAllocations {
		allocationsByPool[allocation.Pool] = append(allocationsByPool[allocation.Pool], allocation)
	}
	*stage = "repair_manager_routes"
	if !snapshot {
		if err := telemetry.LoggedOperationErr(requestCtx, "session_pool.heartbeat.repair_manager_routes", func(operationCtx context.Context) error {
			return c.repairManagerRoutes(operationCtx, manager.ID, managerAllocations)
		}, telemetry.String("session_manager.id", manager.ID)); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	canRetire := !snapshot && (inventory.LocalRunnerIDs != nil || ctx.Request().Header.Get(heartbeat.ReadyHeader) == "")
	*stage = "reconcile_pool_capacity"
	for _, pool := range pools {
		if pool.ManagerID == manager.ID {
			copy := *pool
			copy.PendingRunners = make(map[string]int)
			copy.PendingIdentityRunners = make(map[string]map[string]int)
			for _, allocation := range pendingAllocations {
				if allocation.Pool != pool.Pool || (len(allocation.AuthorizedManagerIDs) > 0 && !containsString(allocation.AuthorizedManagerIDs, manager.ID)) {
					continue
				}
				capability := strconv.FormatBool(strings.EqualFold(allocation.Requirements["dind"], "true"))
				if grant := allocation.WorkloadIdentity; grant != nil {
					if grant.ManagerID == manager.ID {
						if copy.PendingIdentityRunners[grant.Revision] == nil {
							copy.PendingIdentityRunners[grant.Revision] = make(map[string]int)
						}
						copy.PendingIdentityRunners[grant.Revision][capability]++
					}
					continue
				}
				copy.PendingRunners[capability]++
			}
			for _, allocation := range allocationsByPool[pool.Pool] {
				if allocation.RunnerID == "" {
					continue
				}
				// ClaimNext persists the lease before updating the runner status.
				// Include that window in stock-purge protection as well.
				if allocation.Status != core.AllocationLeased && allocation.Status != core.AllocationClaimed && allocation.Status != core.AllocationRunning {
					continue
				}
				protectedRunners[allocation.RunnerID] = true
				if inventory.LocalRunnerIDs != nil && !localRunners[allocation.RunnerID] {
					continue
				}
				if meta, ok := allocationSessionMeta(allocation); ok {
					allocatedRunnerPolicies[allocation.RunnerID] = sessionsettings.SessionMeta{AgentType: meta.AgentType, AutoSuspendEnabled: meta.AutoSuspendEnabled, AutoSuspendMinutes: meta.AutoSuspendMinutes}
				}
			}
			// A supplier cannot remain allocatable when its logical pool is
			// disabled. Propagate the effective state to the remote manager so it
			// retires idle stock instead of merely stopping replenishment.
			copy.Enabled = copy.Enabled && logicalPoolEnabled[pool.Pool]
			for _, runner := range runnersByPool[pool.Pool] {
				age := c.now().Sub(runner.LastSeen)
				if canRetire && runner.Status == core.RunnerIdle && !protectedRunners[runner.ID] && (!copy.Enabled || copy.Draining || age > sessionRunnerHeartbeatTTL) {
					err := telemetry.LoggedOperationErr(requestCtx, "session_pool.heartbeat.retire_idle_runner", func(operationCtx context.Context) error {
						return c.store.RetireRunner(core.WithStaleRunnerFence(operationCtx, runner), manager.ID, runner.ID)
					}, telemetry.String("session_manager.id", manager.ID), telemetry.String("session_runner.id", runner.ID))
					if err == nil {
						slog.Info("idle runner retired", "enabled", copy.Enabled, "draining", copy.Draining, "manager_id", manager.ID, "runner_id", runner.ID,
							"pool", runner.Pool, "last_seen_at", runner.LastSeen, "age_ms", age.Milliseconds(),
							"ttl_ms", sessionRunnerHeartbeatTTL.Milliseconds(), "heartbeat_id", heartbeat.RequestID(ctx.Request()))
						continue
					}
					if !errors.Is(err, core.ErrConflict) {
						return sessionRunnerStoreError(err)
					}
					// A concurrent claim or refresh won the fence. Preserve it until the next inventory.
					protectedRunners[runner.ID] = true
				}
				if runner.Status == core.RunnerDraining {
					continue
				}
				registeredRunnerIDs = append(registeredRunnerIDs, runner.ID)
				if runner.Status == core.RunnerRunning || runner.Status == core.RunnerClaiming {
					protectedRunners[runner.ID] = true
				}
				// Missing workloads must not consume capacity and prevent a replacement
				// from reclaiming an expired lease. Retain their durable registration.
				if inventory.LocalRunnerIDs != nil && !localRunners[runner.ID] {
					continue
				}
				copy.TotalRunners++
				if runner.Status == core.RunnerIdle && !protectedRunners[runner.ID] {
					copy.IdleRunners++
				}
			}
			owned = append(owned, &copy)
		}
	}
	for id := range protectedRunners {
		allocatedRunnerIDs = append(allocatedRunnerIDs, id)
	}
	telemetry.SetAttributes(requestCtx,
		telemetry.Int64("session_pool.heartbeat.pool_count", int64(len(owned))),
		telemetry.Int64("session_pool.heartbeat.runner_count", int64(len(runners))),
		telemetry.Int64("session_pool.heartbeat.allocation_count", int64(len(managerAllocations))),
		telemetry.Int64("session_pool.heartbeat.registered_runner_count", int64(len(registeredRunnerIDs))),
		telemetry.Int64("session_pool.heartbeat.allocated_runner_count", int64(len(allocatedRunnerIDs))),
		telemetry.Int64("session_pool.heartbeat.orphaned_session_count", int64(len(orphanedSessionIDs))),
	)
	*stage = "persist_manager_liveness"
	if _, err = c.authenticateManager(ctx); err != nil {
		return err
	}
	if err := requestCtx.Err(); err != nil {
		return err
	}
	if !snapshot && ctx.Request().Header.Get(heartbeat.ReadyHeader) == "" {
		if err := c.recordManagerHeartbeat(requestCtx, manager, true); err != nil {
			return err
		}
	}
	if inventory.LocalRunnerIDs != nil && len(inventory.SessionStatuses) == len(*inventory.LocalRunnerIDs) {
		heartbeat.LastFullSync.WithLabelValues(manager.ID).Set(float64(c.now().Unix()))
	}
	if err := requestCtx.Err(); err != nil {
		return err
	}
	*stage = "write_response"
	response := map[string]any{
		"ok": true, "at": c.now(), "manager_id": manager.ID, "pools": owned,
		"registered_runner_ids":     registeredRunnerIDs,
		"allocated_runner_ids":      allocatedRunnerIDs,
		"allocated_runner_policies": allocatedRunnerPolicies,
		"orphaned_session_ids":      orphanedSessionIDs,
		"upstream_version":          buildinfo.Version,
	}
	if len(resumeProbes) > 0 {
		response["resume_probes"] = resumeProbes
	}
	return ctx.JSON(http.StatusOK, response)
}

func (c *SessionPoolController) recordManagerHeartbeat(ctx context.Context, manager *core.Manager, ready bool) error {
	instance := "runner"
	if !ready {
		instance = core.UnreadyRunnerInstance
	}
	if c.liveness != nil {
		if err := telemetry.LoggedOperationErr(ctx, "session_pool.heartbeat.touch_manager_liveness", func(operationCtx context.Context) error {
			return c.liveness.TouchManager(operationCtx, manager.ID, instance)
		}, telemetry.String("session_manager.id", manager.ID)); err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to refresh session manager liveness").SetInternal(err)
		}
	} else if err := telemetry.LoggedOperationErr(ctx, "session_pool.heartbeat.update_manager_liveness", func(operationCtx context.Context) error {
		return c.store.TouchManagerHeartbeat(operationCtx, manager.ID, c.now(), ready)
	}, telemetry.String("session_manager.id", manager.ID)); err != nil {
		return sessionRunnerStoreError(err)
	}
	heartbeat.LastAccepted.WithLabelValues(manager.ID).Set(float64(c.now().Unix()))
	return nil
}

// orphanedManagerSessionIDs compares a manager's local workload inventory with
// the parent's durable routes. The response is advisory: the manager performs
// cleanup through its normal idempotent DeleteSession path. If routes cannot be
// read, HeartbeatManager fails instead of risking deletion from an incomplete
// authoritative snapshot.
func (c *SessionPoolController) orphanedManagerSessionIDsWithRoutes(ctx context.Context, managerID string, statuses map[string]string, routes []*portrepos.SessionRoute, allocations []*core.Allocation) ([]string, error) {
	return telemetry.LoggedOperation(ctx, "session_pool.heartbeat.find_orphaned_sessions", func(context.Context) ([]string, error) {
		if c.routes == nil || len(statuses) == 0 {
			return []string{}, nil
		}
		return findOrphanedManagerSessionIDsInRoutes(managerID, statuses, routes, allocations), nil
	}, telemetry.String("session_manager.id", managerID), telemetry.Int64("session_manager.reported_session_count", int64(len(statuses))))
}

func findOrphanedManagerSessionIDsInRoutes(managerID string, statuses map[string]string, routes []*portrepos.SessionRoute, allocations []*core.Allocation) []string {
	known := make(map[string]bool, len(routes)*2+len(allocations))
	for _, route := range routes {
		if route == nil {
			continue
		}
		// Public IDs are globally unique. Preserve a matching route even while
		// its manager assignment is being repaired after a claim or restart.
		known[route.SessionID] = true
		if route.ManagerID == managerID && route.RemoteSessionID != "" {
			known[route.RemoteSessionID] = true
		}
	}
	// A native manager publishes the local process before acknowledging the
	// allocation. A heartbeat in that narrow window sees no RemoteSessionID on
	// the route yet. Preserve the leased runner (and later active states) so the
	// heartbeat cannot delete the process that the ACK is about to attach.
	for _, allocation := range allocations {
		if allocation == nil || allocation.ManagerID != managerID || allocation.RunnerID == "" {
			continue
		}
		switch allocation.Status {
		case core.AllocationLeased, core.AllocationClaimed, core.AllocationRunning:
			known[allocation.RunnerID] = true
		}
	}
	orphaned := make([]string, 0)
	for id := range statuses {
		if id != "" && !known[id] {
			orphaned = append(orphaned, id)
		}
	}
	sort.Strings(orphaned)
	return orphaned
}

func (c *SessionPoolController) reconcileManagerSessionStatuses(ctx context.Context, managerID string, statuses map[string]string) error {
	return telemetry.LoggedOperationErr(ctx, "session_pool.heartbeat.reconcile_session_statuses", func(operationCtx context.Context) error {
		return c.reconcileManagerSessionStatusesInner(operationCtx, managerID, statuses)
	}, telemetry.String("session_manager.id", managerID), telemetry.Int64("session_manager.reported_session_count", int64(len(statuses))))
}

func (c *SessionPoolController) reconcileManagerSessionStatusesInner(ctx context.Context, managerID string, statuses map[string]string) error {
	if c.routes == nil {
		return nil
	}
	routes, err := c.routes.List(ctx, "")
	if err != nil {
		return err
	}
	return c.reconcileManagerSessionStatusesWithRoutes(ctx, managerID, statuses, routes)
}

func (c *SessionPoolController) reconcileManagerSessionStatusesWithRoutes(ctx context.Context, managerID string, statuses map[string]string, routes []*portrepos.SessionRoute) error {
	for _, route := range routes {
		status, ok := statuses[route.RemoteSessionID]
		if !ok || route.ManagerID != managerID || status == "" || route.DeletionRequestID != "" {
			continue
		}
		if route.ResumeFailure != "" || route.Status == "templated" || route.Status == "terminated" {
			continue
		}
		if status == "stable" {
			status = "active"
		}
		direct := route.Transport == portrepos.SessionRouteTransportDirectRuntime
		ttlManaged := route.Tags["session_ttl"] != "" || route.Tags["slackbot_id"] != ""
		// Manager inventory observes the workload, which can be active before
		// the agent socket is ready or while the agent is processing a turn.
		// Require a runtime observation to finish startup or preserve the TTL clock.
		// Once live, only the runtime can distinguish idle from processing.
		if direct && (status == "active" || status == "running") &&
			(ttlManaged || route.Status == "creating" || route.Status == "starting" || route.Status == "resuming" ||
				route.Status == "active" || route.Status == "running") {
			continue
		}
		// Lagging startup snapshots must preserve runtime readiness and the
		// completion timestamp used for TTL cleanup.
		if direct && (status == "starting" || status == "creating") &&
			(ttlManaged || route.Status == "active" || route.Status == "running") {
			continue
		}
		// Suspension is a parent-controlled lifecycle state. A manager may still
		// report the workload's terminal status from a watcher that observed the
		// Pod deletion after suspension completed. Keep the route resumable until
		// an explicit resume changes it to resuming.
		if route.Status == "suspended" && status != "suspended" {
			continue
		}
		// While resume owns the lifecycle transition, stale replicas can still
		// report the deleted pre-resume workload as stopped. Only a live status
		// may complete the transition.
		if route.Status == "resuming" && status != "active" && status != "running" && status != "stable" && status != "resuming" {
			continue
		}
		if route.Transport == portrepos.SessionRouteTransportDirectRuntime &&
			route.Status == "error" && status != "suspended" && status != "stopped" {
			continue
		}
		if route.Status == status {
			continue
		}
		route.Status = status
		route.StatusUpdatedAt = c.now()
		if err := c.routes.Save(ctx, route); err != nil {
			return err
		}
		c.notifyRouteStatus(route)
	}
	return nil
}

func allocationSessionMeta(allocation *core.Allocation) (sessionsettings.SessionMeta, bool) {
	var meta sessionsettings.SessionMeta
	if len(allocation.SessionMeta) > 0 {
		return meta, json.Unmarshal(allocation.SessionMeta, &meta) == nil
	}
	var settings sessionsettings.SessionSettings
	if json.Unmarshal(allocation.ProvisionSettings, &settings) != nil {
		return meta, false
	}
	return settings.Session, true
}

func (c *SessionPoolController) reconcileMissingManagerRunners(ctx context.Context, managerID string, localRunnerIDs []string) error {
	allocations, err := c.listManagerAllocations(ctx, managerID)
	if err != nil {
		return err
	}
	runners, err := c.listManagerRunners(ctx, managerID)
	if err != nil {
		return err
	}
	_, _, err = c.reconcileMissingManagerRunnersWith(ctx, managerID, localRunnerIDs, runners, allocations)
	return err
}

func (c *SessionPoolController) reconcileMissingManagerRunnersWith(ctx context.Context, managerID string, localRunnerIDs []string, runners []*core.Runner, allocations []*core.Allocation) ([]*core.Runner, []*core.Allocation, error) {
	err := telemetry.LoggedOperationErr(ctx, "session_pool.heartbeat.reconcile_missing_runners", func(operationCtx context.Context) error {
		var reconcileErr error
		runners, allocations, reconcileErr = c.reconcileMissingManagerRunnersInner(operationCtx, managerID, localRunnerIDs, runners, allocations)
		return reconcileErr
	}, telemetry.String("session_manager.id", managerID), telemetry.Int64("session_manager.local_runner_count", int64(len(localRunnerIDs))))
	return runners, allocations, err
}

func (c *SessionPoolController) reconcileMissingManagerRunnersInner(ctx context.Context, managerID string, localRunnerIDs []string, runners []*core.Runner, allocations []*core.Allocation) ([]*core.Runner, []*core.Allocation, error) {
	local := make(map[string]bool, len(localRunnerIDs))
	for _, id := range localRunnerIDs {
		local[id] = true
	}
	known := make(map[string]*core.Runner)
	for _, r := range runners {
		if r.ManagerID == managerID {
			known[r.ID] = r
		}
	}
	fencedRunners := make(map[string]bool)
	remainingAllocations := make([]*core.Allocation, 0, len(allocations))
	for _, allocation := range allocations {
		remainingAllocations = append(remainingAllocations, allocation)
		if allocation.ManagerID != managerID || allocation.RunnerID == "" || local[allocation.RunnerID] {
			continue
		}
		// Do not requeue a running allocation: its runtime may already have
		// performed work. If resume was interrupted after changing the route to
		// resuming, roll back only that stale lifecycle marker. The next runtime
		// access will retry resume with the same allocation and durable workspace.
		if allocation.Status == core.AllocationRunning && c.routes != nil {
			route, e := c.routes.Get(ctx, allocation.SessionID)
			if e != nil {
				return nil, nil, e
			}
			if route != nil && route.Status == "resuming" && route.DeletionRequestID == "" && (route.Generation == 0 || runtimeAllocationMatches(allocation, route, c.now())) && !route.StatusUpdatedAt.IsZero() &&
				c.now().Sub(route.StatusUpdatedAt) >= missingResumingRunnerRecoveryDelay {
				log.Printf("[SESSION_RUNNER] Recovering stale resuming session %s after runner %s disappeared from manager %s inventory", allocation.SessionID, allocation.RunnerID, managerID)
				route.Status = "suspended"
				route.StatusUpdatedAt = c.now()
				if e = c.routes.Save(ctx, route); e != nil {
					return nil, nil, e
				}
				c.notifyRouteStatus(route)
			}
			continue
		}
		// A heartbeat is only a snapshot. Preserve in-flight leases and wait
		// through the startup lease before considering an acknowledged but
		// never-connected runtime for recovery.
		if allocation.Status != core.AllocationClaimed || c.now().Before(allocation.LeaseExpiresAt) {
			continue
		}
		// Preserve legacy sessions that reported a status before start fencing existed.
		if c.routes != nil {
			route, e := c.routes.Get(ctx, allocation.SessionID)
			if e != nil {
				return nil, nil, e
			}
			if route != nil && route.Status != "" && route.Status != "starting" && route.Status != "creating" {
				continue
			}
		}
		retried, e := c.store.RequeueUnstarted(core.WithRecovery(ctx, allocation), allocation.SessionID, allocation.RunnerID, allocation.Generation)
		if errors.Is(e, core.ErrConflict) {
			continue
		}
		if errors.Is(e, core.ErrNotFound) {
			remainingAllocations = remainingAllocations[:len(remainingAllocations)-1]
			continue
		}
		if e != nil {
			return nil, nil, e
		}
		remainingAllocations = remainingAllocations[:len(remainingAllocations)-1]
		if known[allocation.RunnerID] != nil {
			if e = c.store.FenceRecoveredRunner(core.WithRunnerFence(ctx, known[allocation.RunnerID]), managerID, allocation.RunnerID); e != nil {
				if !errors.Is(e, core.ErrNotFound) {
					return nil, nil, e
				}
			} else {
				fencedRunners[allocation.RunnerID] = true
			}
		}
		if c.notifier != nil {
			if e = c.notifier.Notify(ctx, retried.Pool); e != nil {
				return nil, nil, e
			}
		}
	}

	allocated := make(map[string]bool, len(remainingAllocations))
	for _, allocation := range remainingAllocations {
		if allocation.RunnerID != "" {
			allocated[allocation.RunnerID] = true
		}
	}
	remainingRunners := make([]*core.Runner, 0, len(runners))
	for _, runner := range runners {
		if runner.ManagerID != managerID || local[runner.ID] || allocated[runner.ID] {
			remainingRunners = append(remainingRunners, runner)
			continue
		}
		if fencedRunners[runner.ID] {
			copy := *runner
			copy.Status = core.RunnerDraining
			copy.UpdatedAt = c.now()
			runner = &copy
		} else if (runner.Status == core.RunnerClaiming || runner.Status == core.RunnerRunning) && c.now().Sub(runner.UpdatedAt) >= sessionRunnerDrainingRetention {
			if err := c.store.FenceRecoveredRunner(core.WithRunnerFence(ctx, runner), managerID, runner.ID); err != nil {
				if errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrNotFound) {
					remainingRunners = append(remainingRunners, runner)
					continue
				}
				return nil, nil, err
			}
			copy := *runner
			copy.Status = core.RunnerDraining
			copy.UpdatedAt = c.now()
			runner = &copy
		}
		if runner.Status != core.RunnerDraining || c.now().Sub(runner.UpdatedAt) < sessionRunnerDrainingRetention {
			remainingRunners = append(remainingRunners, runner)
			continue
		}
		if err := c.store.DeleteRunner(core.WithRunnerFence(ctx, runner), runner.ID); err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, nil, err
		}
	}

	return remainingRunners, remainingAllocations, nil
}

// RetireRunner must succeed before a manager deletes an idle workload.
func (c *SessionPoolController) RetireRunner(ctx echo.Context) error {
	manager, err := c.authenticateManager(ctx)
	if err != nil {
		return err
	}
	runner, err := c.store.GetRunner(ctx.Request().Context(), ctx.Param("runnerId"))
	if errors.Is(err, core.ErrNotFound) {
		runner = &core.Runner{ID: ctx.Param("runnerId"), ManagerID: manager.ID}
	} else if err != nil {
		return sessionRunnerStoreError(err)
	}
	if runner.ManagerID != manager.ID {
		return echo.ErrForbidden
	}
	grant := runnerServiceGrant[retireRunnerOp]{request: ctx.Request(), identity: core.IdentityOf(runner), managerCredential: manager.ConnectionTokenHash}
	if err = c.retireGrantedRunner(ctx, grant, runner); err != nil {
		return sessionRunnerStoreError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) authenticateManager(ctx echo.Context) (*core.Manager, error) {
	req := ctx.Request()
	id := ctx.Param("id")
	token := bearerToken(req)
	if id != "" && token != "" && len(req.Header.Values("Authorization")) == 1 {
		m, err := c.store.GetManager(req.Context(), id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "manager registration unavailable").SetInternal(err)
		}
		if err == nil && m != nil && m.ID == id && m.Enabled && verifySessionRunnerToken(m.ConnectionTokenHash, token) {
			return m, nil
		}
	}
	return nil, echo.NewHTTPError(http.StatusUnauthorized, "invalid manager token")
}

func (c *SessionPoolController) authenticateRunner(ctx echo.Context) (*core.Runner, error) {
	runnerID := ctx.Request().Header.Get("X-Session-Runner-ID")
	runner, err := telemetry.LoggedOperation(ctx.Request().Context(), "heartbeat.load_runner", func(operationCtx context.Context) (*core.Runner, error) {
		return c.store.GetRunner(operationCtx, runnerID)
	}, telemetry.String("session_runner.id", runnerID))
	grant := runnerServiceGrant[heartbeatRunnerOp]{request: ctx.Request(), identity: core.IdentityOf(runner)}
	// A 401 retires the polling runner. Temporary lookup failures must be retryable.
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "runner registration unavailable").SetInternal(err)
	}
	if err != nil || !grant.matches(ctx.Request(), runner) {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "invalid runner token")
	}
	now := c.now()
	if now.Sub(runner.LastSeen) < core.RunnerLivenessWriteInterval {
		return runner, nil
	}
	if err := telemetry.LoggedOperationErr(ctx.Request().Context(), "heartbeat.persist_runner_liveness", func(operationCtx context.Context) error {
		if !grant.matches(ctx.Request(), runner) {
			return core.ErrUnauthorized
		}
		return c.store.TouchRunner(core.WithRunnerFence(operationCtx, runner), runner.ID, now)
	}, telemetry.String("session_runner.id", runner.ID), telemetry.String("session_manager.id", runner.ManagerID)); err != nil {
		return nil, sessionRunnerStoreError(err)
	}
	return runner, nil
}

func (c *SessionPoolController) ensureLogicalPoolExists(ctx context.Context, name string) error {
	_, err := c.store.GetLogicalPool(ctx, name)
	return err
}

func (c *SessionPoolController) authorizeWorkloadIdentityGrant(ctx context.Context, grant core.WorkloadIdentityGrant) (bool, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	revision, err := esmcontrol.AuthorizeWorkloadIdentity(checkCtx, c.managerTunnel, grant.ManagerID, grant.Subject)
	if errors.Is(err, core.ErrUnauthorized) {
		return false, nil
	}
	return err == nil && revision == grant.Revision, err
}

func (c *SessionPoolController) prepareClaimRoute(ctx context.Context, allocation *core.Allocation, runner *core.Runner) error {
	if allocation == nil || runner == nil ||
		(len(allocation.AuthorizedManagerIDs) > 0 && !containsString(allocation.AuthorizedManagerIDs, runner.ManagerID)) {
		return core.ErrUnauthorized
	}
	if c.routes == nil {
		if allocation.WorkloadIdentity != nil {
			return core.ErrUnauthorized
		}
		return nil
	}
	route, err := c.routes.Get(ctx, allocation.SessionID)
	if err != nil || route == nil {
		if err == nil && allocation.WorkloadIdentity != nil {
			return core.ErrConflict
		}
		return err
	}
	if grant := allocation.WorkloadIdentity; grant != nil {
		if route.WorkloadIdentityProfile != grant.Subject.Profile || route.UserID != grant.Subject.UserID ||
			route.Scope != string(grant.Subject.Scope) || route.TeamID != grant.Subject.TeamID ||
			route.WorkloadIdentityTeamID != grant.Subject.ResourceTeamID ||
			!grant.Matches(runner.ManagerID, runner.WorkloadIdentity) {
			return core.ErrUnauthorized
		}
		allowed, err := c.authorizeWorkloadIdentityGrant(ctx, *grant)
		if err != nil {
			return err
		}
		if !allowed {
			return core.ErrUnauthorized
		}
	}
	if route.Generation > allocation.Generation {
		return core.ErrConflict
	}
	if route.Generation != allocation.Generation {
		// A replacement must not inherit the previous runtime's completion TTL.
		route.ResumeFailure = ""
		route.ResumeRetried = false
		route.LastSavedAt = time.Time{}
		route.LastSuspendedAt = time.Time{}
		route.Status = "starting"
		route.StatusUpdatedAt = c.now()
	}
	route.ManagerID = runner.ManagerID
	route.RemoteSessionID = runner.ID
	route.AllocationID = allocation.AllocationID
	route.Generation = allocation.Generation
	route.RuntimeTokenHash = allocation.RuntimeTokenHash
	return c.routes.Save(ctx, route)
}

func (c *SessionPoolController) repairManagerRoutes(ctx context.Context, managerID string, allocations []*core.Allocation) error {
	if c.routes == nil {
		return nil
	}
	for _, allocation := range allocations {
		// WIF routes are published only by the authenticated claim path.
		if allocation.WorkloadIdentity != nil {
			continue
		}
		if allocation.ManagerID != managerID || allocation.RunnerID == "" ||
			(allocation.Status != core.AllocationLeased && allocation.Status != core.AllocationClaimed && allocation.Status != core.AllocationRunning) {
			continue
		}
		route, err := c.routes.Get(ctx, allocation.SessionID)
		if err != nil {
			return err
		}
		if route == nil || (route.RemoteSessionID != "" && route.Generation >= allocation.Generation) {
			continue
		}
		if route.ResumeFailure != "" && route.Generation < allocation.Generation {
			route.ResumeFailure = ""
			route.ResumeRetried = false
			route.LastSavedAt = time.Time{}
			route.LastSuspendedAt = time.Time{}
			route.Status = "starting"
			route.StatusUpdatedAt = c.now()
		}
		route.ManagerID = managerID
		route.RemoteSessionID = allocation.RunnerID
		route.AllocationID = allocation.AllocationID
		route.Generation = allocation.Generation
		route.RuntimeTokenHash = allocation.RuntimeTokenHash
		if err := c.routes.Save(ctx, route); err != nil {
			return err
		}
	}
	return nil
}

func (c *SessionPoolController) listManagerRunners(ctx context.Context, managerID string) ([]*core.Runner, error) {
	if scoped, ok := c.store.(managerScopedSessionRunnerStore); ok {
		return scoped.ListManagerRunners(ctx, managerID)
	}
	runners, err := c.store.ListRunners(ctx, "")
	if err != nil {
		return nil, err
	}
	result := make([]*core.Runner, 0)
	for _, runner := range runners {
		if runner.ManagerID == managerID {
			result = append(result, runner)
		}
	}
	return result, nil
}

func (c *SessionPoolController) listManagerAllocations(ctx context.Context, managerID string) ([]*core.Allocation, error) {
	if scoped, ok := c.store.(managerScopedSessionRunnerStore); ok {
		return scoped.ListManagerAllocations(ctx, managerID)
	}
	allocations, err := c.store.ListAllocations(ctx, "")
	if err != nil {
		return nil, err
	}
	result := make([]*core.Allocation, 0)
	for _, allocation := range allocations {
		if allocation.ManagerID == managerID {
			result = append(result, allocation)
		}
	}
	return result, nil
}

// Only an authenticated runner with the current lease may receive the
// materialized settings. A replacement can win while the route is saved.
type runnerSecretGrant struct {
	managerCredential                     string
	id                                    string
	request                               *http.Request
	session, lease, runner, manager, pool string
	generation                            int64
}

func (g runnerSecretGrant) allows(req *http.Request, a *core.Allocation, now time.Time) bool {
	return req != nil && g.request == req && req.Context().Err() == nil && a != nil && g.id != "" && g.id == a.AllocationID && g.session != "" && g.session == a.SessionID && g.generation > 0 && g.generation == a.Generation &&
		g.runner != "" && g.runner == a.RunnerID && g.manager != "" && g.manager == a.ManagerID && g.pool == a.Pool && g.lease != "" && g.lease == a.LeaseID && a.Status == core.AllocationLeased && now.Before(a.LeaseExpiresAt)
}

func (c *SessionPoolController) deliverRunnerSettings(ctx echo.Context, grant runnerSecretGrant) error {
	allocation, err := c.store.GetAllocation(ctx.Request().Context(), grant.session)
	if err != nil || !grant.allows(ctx.Request(), allocation, c.now()) {
		return echo.NewHTTPError(http.StatusConflict)
	}

	var settings *sessionsettings.SessionSettings
	if len(allocation.ProvisionSettings) > 0 {
		if err := json.Unmarshal(allocation.ProvisionSettings, &settings); err != nil {
			return echo.NewHTTPError(http.StatusConflict)
		}
	}
	if settings != nil {
		if settings.Session.ID != "" && settings.Session.ID != grant.session {
			return echo.NewHTTPError(http.StatusConflict)
		}
		settings.ParentRuntime = &sessionsettings.ParentRuntimeConfig{Enabled: true, SessionID: allocation.SessionID, ManagerID: grant.manager, Token: allocation.RuntimeToken, Generation: allocation.Generation}
	}
	copy := *allocation
	copy.RuntimeToken, copy.RuntimeTokenHash, copy.ProvisionSettings = "", "", nil
	copy.SettingsID, copy.RunnerRegistration = "", ""
	runner, err := c.store.GetRunner(ctx.Request().Context(), grant.runner)
	if err != nil || runner == nil || runner.Status != core.RunnerClaiming || !c.runnerSupplyForAllocation(ctx.Request().Context(), runner, grant.managerCredential, true, allocation.Requirements) || core.RegistrationDigest(runner) != allocation.RunnerRegistration || runner.ID != grant.runner || runner.ManagerID != grant.manager || runner.Pool != grant.pool || !verifySessionRunnerToken(runner.TokenHash, bearerToken(ctx.Request())) {
		return echo.ErrForbidden
	}
	latest, err := c.store.GetAllocation(ctx.Request().Context(), grant.session)
	if err != nil || !grant.allows(ctx.Request(), latest, c.now()) || !maps.Equal(latest.Requirements, allocation.Requirements) || !slices.Equal(latest.AuthorizedManagerIDs, allocation.AuthorizedManagerIDs) || latest.RunnerRegistration != allocation.RunnerRegistration || latest.RuntimeToken != allocation.RuntimeToken || !bytes.Equal(latest.ProvisionSettings, allocation.ProvisionSettings) {
		return echo.ErrConflict
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]any{"allocation": &copy, "lease_id": allocation.LeaseID, "runtime_token": allocation.RuntimeToken, "settings": settings})
}

func redactManager(manager *core.Manager) *core.Manager {
	copy := *manager
	copy.ConnectionTokenHash = ""
	copy.RegistrationTokenHash = ""
	return &copy
}

func newSessionRunnerToken() (string, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token := hex.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(hash[:]), nil
}

func verifySessionRunnerToken(expectedHash, token string) bool {
	decoded, err := hex.DecodeString(expectedHash)
	if err != nil || len(decoded) != sha256.Size || token == "" {
		return false
	}
	candidate := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(decoded, candidate[:]) == 1
}

func bearerToken(req *http.Request) string {
	const prefix = "Bearer "
	header := req.Header.Get(echo.HeaderAuthorization)
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return strings.TrimPrefix(header, prefix)
}

func validatePoolSubject(kind core.SubjectType, id string) error {
	if (kind != core.SubjectUser && kind != core.SubjectTeam) || strings.TrimSpace(id) == "" {
		return errors.New("subject_type must be user or team and subject_id is required")
	}
	return nil
}

func validatePoolBindingSubject(kind core.SubjectType, id string) error {
	if kind == core.SubjectAll {
		if strings.TrimSpace(id) != "" {
			return errors.New("subject_id must be empty when subject_type is all")
		}
		return nil
	}
	return validatePoolSubject(kind, id)
}

func validatePoolBindingRole(kind core.SubjectType, binding *core.Binding) error {
	for _, role := range binding.Roles {
		if role != core.BindingRoleUse && role != core.BindingRoleManage {
			return errors.New("roles may only contain use and manage")
		}
	}
	role := binding.Role
	if role != core.BindingRoleUse && role != core.BindingRoleManage && role != core.BindingRoleManageAndUse {
		return errors.New("at least one of use or manage role is required")
	}
	if kind == core.SubjectAll && role.GrantsManage() {
		return errors.New("all binding cannot have manage role")
	}
	return nil
}

func (c *SessionPoolController) canManagePool(ctx context.Context, user *entities.User, pool string) (bool, error) {
	if user == nil {
		return false, nil
	}
	if user.IsAdmin() {
		return true, nil
	}
	bindings, err := c.store.ListBindings(ctx, pool)
	if err != nil {
		return false, err
	}
	return canManagePoolFromBindings(user, pool, bindings), nil
}

func parseRunnerWait(raw string) time.Duration {
	if raw == "" {
		return 30 * time.Second
	}
	duration, err := time.ParseDuration(raw)
	if err != nil {
		if seconds, parseErr := strconv.Atoi(raw); parseErr == nil {
			duration = time.Duration(seconds) * time.Second
		}
	}
	if duration < 0 {
		return 0
	}
	if duration > 30*time.Second {
		return 30 * time.Second
	}
	return duration
}

func sessionRunnerStoreError(err error) error {
	switch {
	case errors.Is(err, core.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, err.Error())
	case errors.Is(err, core.ErrConflict):
		return echo.NewHTTPError(http.StatusConflict, err.Error())
	case errors.Is(err, core.ErrUnauthorized):
		return echo.NewHTTPError(http.StatusForbidden, err.Error())
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
}

// Reject a stale upload before the persistence backend accepts EOF.
type checkedSnapshotReader struct {
	io.Reader
	check func() bool
}

func (r *checkedSnapshotReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if err == io.EOF && !r.check() {
		return n, core.ErrConflict
	}
	return n, err
}
