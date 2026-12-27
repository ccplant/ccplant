package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"golang.org/x/sync/errgroup"
)

type adminRunnerInventoryItem struct {
	ID                  string             `json:"id"`
	ManagerID           string             `json:"manager_id"`
	ManagerName         string             `json:"manager_name,omitempty"`
	Pool                string             `json:"pool,omitempty"`
	FromPool            bool               `json:"from_pool"`
	Status              core.RunnerStatus  `json:"status"`
	SessionID           string             `json:"session_id,omitempty"`
	Online              bool               `json:"online"`
	Connectivity        runnerConnectivity `json:"connectivity"`
	WorkloadState       string             `json:"workload_state"`
	ManagerOnline       bool               `json:"manager_online"`
	ManagerConnectivity string             `json:"manager_connectivity"`
	CreatedAt           time.Time          `json:"created_at,omitempty"`
	UpdatedAt           time.Time          `json:"updated_at,omitempty"`
	LastSeen            time.Time          `json:"last_seen,omitempty"`
}

type runnerConnectivity struct {
	State      string     `json:"state"`
	Source     string     `json:"source,omitempty"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
}

const (
	runnerConnectivityOnline  = "online"
	runnerConnectivityOffline = "offline"
	runnerConnectivityUnknown = "unknown"
	workloadPresent           = "present"
	workloadMissing           = "missing"
	workloadUnknown           = "unknown"
)

type managerRunnerStatus struct {
	RunningRunnerIDs []string `json:"running_runner_ids"`
	UsedRunnerIDs    []string `json:"used_runner_ids"`
}

type managerOperationalStatus struct {
	Manager *core.Manager   `json:"manager"`
	Pools   []string        `json:"pools"`
	Online  bool            `json:"online"`
	Status  json.RawMessage `json:"status,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// ListManageablePoolStatus returns only pools for which the caller has a
// manage binding and managers which supply those pools. Manager status is
// deliberately fetched live over the outbound control tunnel on every call.
func (c *SessionPoolController) ListManageablePoolStatus(ctx echo.Context) error {
	return runPoolOperation(c, ctx, ctx.Param("pool"), c.listManageablePoolStatus)
}

func (c *SessionPoolController) listManageablePoolStatus(ctx echo.Context, g poolGrant[poolCapacity]) error {
	if !g.matches(c, ctx, ctx.Param("pool")) {
		return poolDenied()
	}
	requestCtx := ctx.Request().Context()
	var pools []*core.LogicalPool
	var bindings []*core.Binding
	var suppliers []*core.PoolSupplier
	var managers []*core.Manager
	group, groupCtx := errgroup.WithContext(requestCtx)
	group.Go(func() (err error) { pools, err = c.store.ListLogicalPools(groupCtx); return err })
	group.Go(func() (err error) { bindings, err = c.store.ListBindings(groupCtx, ""); return err })
	group.Go(func() (err error) { suppliers, err = c.store.ListPoolSuppliers(groupCtx); return err })
	group.Go(func() (err error) { managers, err = c.store.ListManagers(groupCtx); return err })
	if err := group.Wait(); err != nil {
		return sessionRunnerStoreError(err)
	}
	manageable := make(map[string]bool)
	visiblePools := make([]*core.LogicalPool, 0)
	for _, pool := range pools {
		if g.actor.CanManagePool(pool.Name, bindings) {
			manageable[pool.Name] = true
			visiblePools = append(visiblePools, pool)
		}
	}
	managerPools := map[string][]string{}
	for _, supplier := range suppliers {
		if manageable[supplier.Pool] {
			managerPools[supplier.ManagerID] = append(managerPools[supplier.ManagerID], supplier.Pool)
		}
	}
	statuses := make([]managerOperationalStatus, 0, len(managerPools))
	for _, manager := range managers {
		if ownedPools := managerPools[manager.ID]; len(ownedPools) > 0 {
			statuses = append(statuses, managerOperationalStatus{Manager: redactManager(manager), Pools: ownedPools})
		}
	}
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func(status *managerOperationalStatus) {
			defer wg.Done()
			if c.managerTunnel == nil || !c.managerTunnel.IsConnected(requestCtx, status.Manager.ID) {
				status.Error = "session manager control channel is offline"
				return
			}
			query := url.Values{}
			for _, pool := range status.Pools {
				query.Add("pool", pool)
			}
			req, _ := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://manager/internal/esm-management/status?"+query.Encode(), nil)
			resp, callErr := c.managerTunnel.Do(requestCtx, status.Manager.ID, "", "", req)
			if callErr != nil {
				status.Error = callErr.Error()
				return
			}
			defer resp.Body.Close()
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			if readErr != nil {
				status.Error = readErr.Error()
				return
			}
			if resp.StatusCode != http.StatusOK {
				status.Error = "session manager returned " + resp.Status
				return
			}
			status.Online, status.Status = true, json.RawMessage(body)
		}(&statuses[i])
	}
	wg.Wait()
	// A tunnel round trip may outlive a management binding or supplier.
	if !g.matches(c, ctx, "") {
		return poolDenied()
	}
	if len(statuses) > 0 {
		current, err := c.store.ListBindings(requestCtx, "")
		if err != nil {
			return sessionRunnerStoreError(err)
		}
		for _, pool := range visiblePools {
			live, err := c.store.GetLogicalPool(requestCtx, pool.Name)
			if err != nil || live == nil || !live.CreatedAt.Equal(pool.CreatedAt) || !g.actor.CanManagePool(pool.Name, current) {
				return poolDenied()
			}
		}
		for _, supplier := range suppliers {
			if !manageable[supplier.Pool] {
				continue
			}
			live, err := c.store.GetPoolSupplier(requestCtx, supplier.ManagerID, supplier.Pool)
			if err != nil || live == nil || !live.CreatedAt.Equal(supplier.CreatedAt) || !live.UpdatedAt.Equal(supplier.UpdatedAt) {
				return poolDenied()
			}
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_pools": visiblePools, "session_managers": statuses})
}

func canManagePoolFromBindings(user *entities.User, pool string, bindings []*core.Binding) bool {
	if user == nil {
		return false
	}
	if user.IsAdmin() {
		return true
	}
	for _, binding := range bindings {
		if binding == nil || binding.Pool != pool || !binding.Enabled || !binding.GrantsManage() {
			continue
		}
		if binding.SubjectType == core.SubjectUser && user.OwnsResource(entities.UserID(binding.SubjectID)) {
			return true
		}
		if binding.SubjectType == core.SubjectTeam && user.IsMemberOfTeam(binding.SubjectID) {
			return true
		}
	}
	return false
}

func (c *SessionPoolController) GetManagerLogs(ctx echo.Context) error {
	managerID := ctx.Param("id")
	if err := c.requireManageableManager(ctx, managerID, entities.PermissionSessionManagerLogs); err != nil {
		return err
	}
	// Pod logs belong to the independently authorized Runner endpoint.
	if ctx.QueryParam("session_id") != "" || ctx.QueryParam("runner_id") != "" {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	return c.proxyManagerLogs(ctx, managerID, "", "")
}

func (c *SessionPoolController) RestartManager(ctx echo.Context) error {
	return c.proxyManagerOperation(ctx, ctx.Param("id"), "/internal/esm-management/restart", []byte("{}"))
}

func (c *SessionPoolController) UpgradeManager(ctx echo.Context) error {
	var request struct {
		Version string `json:"version"`
	}
	if err := ctx.Bind(&request); err != nil || strings.TrimSpace(request.Version) == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "version is required")
	}
	body, err := json.Marshal(map[string]string{"version": strings.TrimSpace(request.Version)})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to encode upgrade request").SetInternal(err)
	}
	return c.proxyManagerOperation(ctx, ctx.Param("id"), "/internal/esm-management/upgrade", body)
}

func (c *SessionPoolController) proxyManagerOperation(ctx echo.Context, managerID, path string, body []byte) error {
	op := entities.PermissionSessionManagerRestart
	if path == "/internal/esm-management/upgrade" {
		op = entities.PermissionSessionManagerUpgrade
	} else if path != "/internal/esm-management/restart" {
		return managerMissing()
	}
	if err := c.requireManageableManager(ctx, managerID, op); err != nil {
		return err
	}
	if c.managerTunnel == nil || !c.managerTunnel.IsConnected(ctx.Request().Context(), managerID) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager control channel is offline")
	}
	req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodPost, "http://manager"+path, bytes.NewReader(body))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create session manager operation").SetInternal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.managerTunnel.Do(ctx.Request().Context(), managerID, "", "", req)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, "session manager operation failed").SetInternal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	for key, values := range resp.Header {
		for _, value := range values {
			ctx.Response().Header().Add(key, value)
		}
	}
	ctx.Response().WriteHeader(resp.StatusCode)
	_, err = io.Copy(ctx.Response(), resp.Body)
	return err
}

func (c *SessionPoolController) GetRunnerLogs(ctx echo.Context) error {
	g, ok := runnerPermit[runnerLogOp](ctx)
	if !ok {
		return echo.ErrForbidden
	}
	return serveRunnerLog(c, ctx, g, "", "")
}

// ListAdminRunners returns the complete runner inventory. Durable runner and
// allocation records describe pooled workloads; live manager status fills in
// direct sessions which do not have a pool record.
func (c *SessionPoolController) ListAdminRunners(ctx echo.Context) error {
	g, allowed := runnerPermit[runnerListOp](ctx)
	if !allowed {
		return echo.ErrForbidden
	}
	requestCtx := ctx.Request().Context()
	runners, err := c.store.ListRunners(requestCtx, "")
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	allocations, err := c.store.ListAllocations(requestCtx, "")
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	managers, err := c.store.ListManagers(requestCtx)
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	if ctx.QueryParam("scope") == string(core.ManagerScopeSystem) {
		systemManagers := managers[:0]
		for _, manager := range managers {
			if isSystemManager(manager) {
				systemManagers = append(systemManagers, manager)
			}
		}
		managers = systemManagers
	}

	managerNames := make(map[string]string, len(managers))
	visibleManagers := make(map[string]bool, len(managers))
	managerConnectivity := make(map[string]string, len(managers))
	items := make(map[string]*adminRunnerInventoryItem, len(runners))
	sessionItems := make(map[string]*adminRunnerInventoryItem, len(allocations))
	draining := make(map[string]bool)
	for _, manager := range managers {
		managerNames[manager.ID] = manager.Name
		visibleManagers[manager.ID] = true
		managerConnectivity[manager.ID] = c.connectionState(requestCtx, manager.ID)
	}
	for _, runner := range runners {
		if !visibleManagers[runner.ManagerID] {
			continue
		}
		// Draining runners are deletion tombstones, not usable inventory. They
		// remain persisted briefly for fencing but should not appear as runners
		// that an administrator can inspect or operate.
		if runner.Status == core.RunnerDraining {
			draining[runner.ManagerID+"\x00"+runner.ID] = true
			continue
		}
		items[runner.ManagerID+"\x00"+runner.ID] = &adminRunnerInventoryItem{
			ID: runner.ID, ManagerID: runner.ManagerID, ManagerName: managerNames[runner.ManagerID],
			Pool: runner.Pool, FromPool: true, Status: runner.Status,
			CreatedAt: runner.CreatedAt, UpdatedAt: runner.UpdatedAt, LastSeen: runner.LastSeen,
		}
	}
	for _, allocation := range allocations {
		if allocation.RunnerID == "" {
			continue
		}
		if item := items[allocation.ManagerID+"\x00"+allocation.RunnerID]; item != nil && item.Pool == allocation.Pool {
			item.SessionID = allocation.SessionID
			sessionItems[allocation.ManagerID+"\x00"+allocation.SessionID] = item
			continue
		}
		// Older allocation records may not carry ManagerID. Runner IDs are
		// cluster-unique, so retain the association when there is one match.
		for key, item := range items {
			if allocation.ManagerID == "" && item.Pool == allocation.Pool && strings.HasSuffix(key, "\x00"+allocation.RunnerID) {
				item.SessionID = allocation.SessionID
				sessionItems[item.ManagerID+"\x00"+allocation.SessionID] = item
				break
			}
		}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	managerStatusKnown := make(map[string]bool, len(managers))
	for _, manager := range managers {
		manager := manager
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.managerTunnel == nil || managerConnectivity[manager.ID] != runnerConnectivityOnline {
				return
			}
			req, _ := http.NewRequestWithContext(requestCtx, http.MethodGet, "http://manager/internal/esm-management/status", nil)
			resp, callErr := c.managerTunnel.Do(requestCtx, manager.ID, "", "", req)
			if callErr != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var status managerRunnerStatus
			if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&status) != nil {
				return
			}
			used := make(map[string]bool, len(status.UsedRunnerIDs))
			for _, id := range status.UsedRunnerIDs {
				used[id] = true
			}
			mu.Lock()
			defer mu.Unlock()
			managerStatusKnown[manager.ID] = true
			for _, id := range status.RunningRunnerIDs {
				key := manager.ID + "\x00" + id
				if draining[key] {
					continue
				}
				if item := items[key]; item != nil {
					item.WorkloadState = workloadPresent
					continue
				}
				if item := sessionItems[key]; item != nil {
					item.WorkloadState = workloadPresent
					continue
				}
				item := &adminRunnerInventoryItem{ID: id, ManagerID: manager.ID, ManagerName: manager.Name, FromPool: false, Status: core.RunnerIdle, WorkloadState: workloadPresent}
				if used[id] {
					item.Status = core.RunnerRunning
					item.SessionID = id
				}
				items[key] = item
			}
		}()
	}
	wg.Wait()

	result := make([]*adminRunnerInventoryItem, 0, len(items))
	for _, item := range items {
		item.ManagerConnectivity = managerConnectivity[item.ManagerID]
		item.ManagerOnline = item.ManagerConnectivity == runnerConnectivityOnline
		if item.WorkloadState == "" {
			item.WorkloadState = workloadUnknown
			if managerStatusKnown[item.ManagerID] {
				item.WorkloadState = workloadMissing
			}
		}
		item.Connectivity = c.runnerConnectivity(requestCtx, item)
		item.Online = item.Connectivity.State == runnerConnectivityOnline
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ManagerName != result[j].ManagerName {
			return result[i].ManagerName < result[j].ManagerName
		}
		return result[i].ID < result[j].ID
	})
	if !g.matches(ctx) {
		return echo.ErrForbidden
	}
	return ctx.JSON(http.StatusOK, map[string]any{"session_runners": result})
}

func (c *SessionPoolController) connectionState(ctx context.Context, id string) string {
	if c.liveness != nil {
		connected, err := c.liveness.IsManagerConnected(ctx, id)
		if err != nil {
			return runnerConnectivityUnknown
		}
		if connected {
			return runnerConnectivityOnline
		}
		return runnerConnectivityOffline
	}
	if c.managerTunnel == nil {
		return runnerConnectivityUnknown
	}
	if c.managerTunnel.IsConnected(ctx, id) {
		return runnerConnectivityOnline
	}
	return runnerConnectivityOffline
}

func (c *SessionPoolController) runnerConnectivity(ctx context.Context, item *adminRunnerInventoryItem) runnerConnectivity {
	if item == nil {
		return runnerConnectivity{State: runnerConnectivityUnknown}
	}
	if item.Status == core.RunnerRunning {
		if item.SessionID == "" {
			return runnerConnectivity{State: runnerConnectivityUnknown, Source: "direct_runtime"}
		}
		return runnerConnectivity{State: c.connectionState(ctx, item.SessionID), Source: "direct_runtime"}
	}
	if item.LastSeen.IsZero() {
		return runnerConnectivity{State: runnerConnectivityUnknown, Source: "runner_api"}
	}
	observed := item.LastSeen
	if c.now().Sub(observed) <= sessionManagerHeartbeatTTL {
		return runnerConnectivity{State: runnerConnectivityOnline, Source: "runner_api", ObservedAt: &observed}
	}
	return runnerConnectivity{State: runnerConnectivityOffline, Source: "runner_api", ObservedAt: &observed}
}

func (c *SessionPoolController) GetAdminRunnerLogs(ctx echo.Context) error {
	g, ok := runnerPermit[runnerAdminLogOp](ctx)
	if !ok {
		return echo.ErrForbidden
	}
	managerID := strings.TrimSpace(ctx.QueryParam("manager_id"))
	if managerID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "manager_id is required")
	}
	manager, err := c.store.GetManager(ctx.Request().Context(), managerID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
	}
	if ctx.QueryParam("scope") == string(core.ManagerScopeSystem) && !isSystemManager(manager) {
		return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
	}
	sessionID := strings.TrimSpace(ctx.QueryParam("session_id"))
	return serveRunnerLog(c, ctx, g, managerID, sessionID)
}

// GetAdminManagerLogs returns operational logs for any registered session
// manager. Unlike the pool-scoped endpoint, this is restricted to admins and
// does not require the caller to have a manage binding for one of its pools.
func (c *SessionPoolController) GetAdminManagerLogs(ctx echo.Context) error {
	managerID := strings.TrimSpace(ctx.Param("id"))
	manager, err := c.store.GetManager(ctx.Request().Context(), managerID)
	grant, e := grantManager(ctx, entities.PermissionSessionManagerAdminLogs, manager)
	if err != nil || e != nil || !grant.matches(ctx, entities.PermissionSessionManagerAdminLogs, manager) {
		return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
	}
	return c.proxyManagerLogs(ctx, managerID, "", "")
}

func isSystemManager(manager *core.Manager) bool {
	// Managers created before scope was introduced have an empty scope and were
	// control-plane (system) managers.
	return manager.Scope == "" || manager.Scope == core.ManagerScopeSystem
}

// DeleteAdminRunner asks the owning manager to delete the complete workload,
// then removes the parent-side allocation, runner record, and route metadata.
// A manager-side 404 is idempotent: stale parent records are still cleaned up.
// When an offline manager is permanently gone, force=true skips the unreachable
// manager call and removes only its stale parent-side metadata.
func (c *SessionPoolController) DeleteAdminRunner(ctx echo.Context) error {
	g, ok := runnerPermit[runnerDeleteOp](ctx)
	if !ok {
		return echo.ErrForbidden
	}
	requestCtx := ctx.Request().Context()
	runnerID := strings.TrimSpace(ctx.Param("id"))
	managerID := strings.TrimSpace(ctx.QueryParam("manager_id"))
	if runnerID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "runner id is required")
	}
	if managerID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "manager_id is required")
	}
	if _, err := c.store.GetManager(requestCtx, managerID); err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
	}
	runner, targets, err := c.runnerRemovalTargets(ctx, g, managerID)
	if err != nil {
		return err
	}
	writes, ok := c.store.(runnerDeletionStore)
	if !ok {
		return echo.ErrServiceUnavailable
	}
	managerConnected := c.managerTunnel != nil && c.managerTunnel.IsConnected(requestCtx, managerID)
	force := strings.EqualFold(strings.TrimSpace(ctx.QueryParam("force")), "true")
	if !managerConnected && !force {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager control channel is offline")
	}

	var routes []*portrepos.SessionRoute
	versions := map[string]int64{}
	routeWriter, canDelete := c.routes.(interface {
		DeleteRunnerRoute(context.Context, *portrepos.SessionRoute) error
	})
	if c.routes != nil {
		if !canDelete {
			return echo.ErrServiceUnavailable
		}
		rows, err := c.routes.List(requestCtx, "")
		if err != nil {
			return echo.ErrServiceUnavailable
		}
		for _, route := range rows {
			if route.ManagerID != managerID {
				continue
			}
			match := route.RemoteSessionID == runnerID
			for _, a := range targets {
				if route.SessionID == a.SessionID {
					if route.Generation > 0 && route.Generation != a.Generation {
						return echo.ErrConflict
					}
					match = true
				}
			}
			if !match {
				continue
			}
			version, found, err := writes.RunnerConfigurationVersion(requestCtx, route.SessionID)
			if err != nil {
				return sessionRunnerStoreError(err)
			}
			if found {
				versions[route.SessionID] = version
			}
			routes = append(routes, route)
		}
	}
	if managerConnected {
		targetURL := "http://manager/internal/esm-management/runners/" + url.PathEscape(runnerID)
		req, _ := http.NewRequestWithContext(requestCtx, http.MethodDelete, targetURL, nil)
		resp, err := c.managerTunnel.Do(requestCtx, managerID, "", "", req)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadGateway, "session manager operation failed").SetInternal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			return echo.NewHTTPError(http.StatusBadGateway, "session manager failed to delete runner: "+strings.TrimSpace(string(body)))
		}
	}

	if !g.matches(ctx) {
		return echo.ErrForbidden
	}

	for _, a := range targets {
		if err := writes.DeleteRunnerAllocationIfCurrent(requestCtx, a); err != nil {
			return sessionRunnerStoreError(err)
		}

	}
	if runner != nil {
		if err := writes.DeleteRunnerIfCurrent(requestCtx, runner); err != nil {
			return sessionRunnerStoreError(err)
		}
	}
	for _, route := range routes {
		if !g.matches(ctx) {
			return echo.ErrForbidden
		}
		if _, err := c.store.GetAllocation(requestCtx, route.SessionID); !errors.Is(err, core.ErrNotFound) {
			return echo.ErrConflict
		}
		if err := routeWriter.DeleteRunnerRoute(requestCtx, route); err != nil {
			return echo.ErrConflict
		}
		if v, ok := versions[route.SessionID]; ok {
			if err := writes.DeleteRunnerConfiguration(requestCtx, route.SessionID, v); err != nil {
				return sessionRunnerStoreError(err)
			}
		}
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SessionPoolController) proxyManagerLogs(ctx echo.Context, managerID, runnerID, sessionID string) error {
	return c.proxyCheckedLogs(ctx, managerID, runnerID, sessionID, nil)
}
func (c *SessionPoolController) proxyCheckedLogs(ctx echo.Context, managerID, runnerID, sessionID string, check func() bool) error {
	if runnerID != "" && (check == nil || !check()) {
		return echo.ErrConflict
	}
	if c.managerTunnel == nil || !c.managerTunnel.IsConnected(ctx.Request().Context(), managerID) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager control channel is offline")
	}
	values := url.Values{}
	tail, _ := strconv.Atoi(ctx.QueryParam("tail"))
	if tail < 1 || tail > 5000 {
		tail = 200
	}
	values.Set("tail", strconv.Itoa(tail))
	if runnerID != "" {
		values.Set("runner_id", runnerID)
	}
	if sessionID != "" {
		values.Set("session_id", sessionID)
	}
	req, _ := http.NewRequestWithContext(ctx.Request().Context(), http.MethodGet, "http://manager/internal/esm-management/logs?"+values.Encode(), nil)
	resp, err := c.managerTunnel.Do(ctx.Request().Context(), managerID, "", "", req)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, "session manager operation failed").SetInternal(err)
	}
	defer resp.Body.Close()
	if check != nil && !check() {
		return echo.ErrConflict
	}
	for key, values := range resp.Header {
		for _, value := range values {
			ctx.Response().Header().Add(key, value)
		}
	}
	ctx.Response().WriteHeader(resp.StatusCode)
	_, err = io.Copy(ctx.Response(), resp.Body)
	return err
}

func (c *SessionPoolController) requireManageableManager(ctx echo.Context, managerID string, op entities.Permission) error {
	actor, err := managerActor(ctx, op)
	if err != nil {
		return err
	}
	grant := managerGrant{actor: actor, request: ctx.Request(), op: op, id: managerID}
	m, err := c.store.GetManager(ctx.Request().Context(), managerID)
	if err != nil || m == nil || !m.Enabled || m.ID != managerID {
		return managerMissing()
	}

	suppliers, err := c.store.ListPoolSuppliers(ctx.Request().Context())
	if err != nil {
		return sessionRunnerStoreError(err)
	}
	for _, supplier := range suppliers {
		if supplier.Enabled && supplier.ManagerID == managerID {
			if bindings, checkErr := c.store.ListBindings(ctx.Request().Context(), supplier.Pool); checkErr != nil {
				return sessionRunnerStoreError(checkErr)
			} else if current, e := managerActor(ctx, op); actor.CanManagePool(supplier.Pool, bindings) && e == nil && grant.request == ctx.Request() && grant.id == ctx.Param("id") && grant.actor == current && grant.op == op {
				return nil
			}
		}
	}
	return echo.NewHTTPError(http.StatusNotFound, "session manager not found")
}
