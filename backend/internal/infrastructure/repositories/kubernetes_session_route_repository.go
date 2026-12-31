package repositories

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

const (
	SessionRouteSecretPrefix = "agentapi-session-route-"
	SessionRouteSecretKey    = "route.json"
	LabelSessionRoute        = "agentapi.proxy/session-route"
	sessionRouteCacheTTL     = 2 * time.Second
)

type routeJSON struct {
	SessionID                  string                            `json:"session_id"`
	RemoteSessionID            string                            `json:"remote_session_id"`
	ManagerID                  string                            `json:"manager_id,omitempty"`
	HMACSecret                 string                            `json:"hmac_secret"`
	Transport                  string                            `json:"transport,omitempty"`
	RuntimeTokenHash           string                            `json:"runtime_token_hash,omitempty"`
	AllocationID               string                            `json:"allocation_id,omitempty"`
	Generation                 int64                             `json:"generation,omitempty"`
	UserID                     string                            `json:"user_id,omitempty"`
	Scope                      string                            `json:"scope,omitempty"`
	TeamID                     string                            `json:"team_id,omitempty"`
	Pool                       string                            `json:"pool,omitempty"`
	WorkloadIdentityProfile    string                            `json:"workload_identity_profile,omitempty"`
	WorkloadIdentityTeamID     string                            `json:"workload_identity_team_id,omitempty"`
	Tags                       map[string]string                 `json:"tags,omitempty"`
	StartedAt                  time.Time                         `json:"started_at,omitempty"`
	AgentType                  string                            `json:"agent_type,omitempty"`
	InitialMessage             string                            `json:"initial_message,omitempty"`
	Annotations                entities.SessionAnnotations       `json:"annotations,omitempty"`
	Status                     string                            `json:"status,omitempty"`
	ResumeRetried              bool                              `json:"resume_retried,omitempty"`
	LastSavedAt                time.Time                         `json:"last_saved_at,omitempty"`
	ResumeFailure              string                            `json:"resume_failure,omitempty"`
	LastSuspendedAt            time.Time                         `json:"last_suspended_at,omitempty"`
	StatusUpdatedAt            time.Time                         `json:"status_updated_at,omitempty"`
	DeletionRequestID          string                            `json:"deletion_request_id,omitempty"`
	ContextTemplateID          string                            `json:"context_template_id,omitempty"`
	SettingsName               string                            `json:"settings_name,omitempty"`
	AuthorizedSecretIDs        []string                          `json:"authorized_secret_ids,omitempty"`
	AuthorizedSecretReferences []entities.ProfileSecretReference `json:"authorized_secret_references,omitempty"`
	Sandbox                    *portrepos.SessionSandboxRuntime  `json:"sandbox,omitempty"`
}

// KubernetesSessionRouteRepository implements SessionRouteRepository using Kubernetes Secrets
type KubernetesSessionRouteRepository struct {
	client    kubernetes.Interface
	namespace string
	cacheMu   sync.RWMutex
	cache     map[string]cachedSessionRoute
	loads     singleflight.Group
	listCache []*portrepos.SessionRoute
	listUntil time.Time
	listLoad  singleflight.Group
}

type cachedSessionRoute struct {
	route     *portrepos.SessionRoute
	expiresAt time.Time
}

// NewKubernetesSessionRouteRepository creates a new KubernetesSessionRouteRepository
func NewKubernetesSessionRouteRepository(client kubernetes.Interface, namespace string) *KubernetesSessionRouteRepository {
	return &KubernetesSessionRouteRepository{client: client, namespace: namespace, cache: make(map[string]cachedSessionRoute)}
}

func (r *KubernetesSessionRouteRepository) secretName(sessionID string) string {
	name := SessionRouteSecretPrefix + sessionID
	if len(name) > 253 {
		name = name[:253]
	}
	return name
}

// Save creates or updates a session route secret
func (r *KubernetesSessionRouteRepository) Save(ctx context.Context, route *portrepos.SessionRoute) error {
	data, err := json.Marshal(&routeJSON{
		SessionID:        route.SessionID,
		RemoteSessionID:  route.RemoteSessionID,
		ManagerID:        route.ManagerID,
		HMACSecret:       route.HMACSecret,
		Transport:        route.Transport,
		RuntimeTokenHash: route.RuntimeTokenHash,
		AllocationID:     route.AllocationID, Generation: route.Generation,
		UserID:                     route.UserID,
		Scope:                      route.Scope,
		TeamID:                     route.TeamID,
		Pool:                       route.Pool,
		WorkloadIdentityProfile:    route.WorkloadIdentityProfile,
		WorkloadIdentityTeamID:     route.WorkloadIdentityTeamID,
		Tags:                       route.Tags,
		StartedAt:                  route.StartedAt,
		AgentType:                  route.AgentType,
		InitialMessage:             route.InitialMessage,
		Annotations:                route.Annotations,
		Status:                     route.Status,
		StatusUpdatedAt:            route.StatusUpdatedAt,
		ResumeRetried:              route.ResumeRetried,
		LastSavedAt:                route.LastSavedAt,
		ResumeFailure:              route.ResumeFailure,
		LastSuspendedAt:            route.LastSuspendedAt,
		DeletionRequestID:          route.DeletionRequestID,
		ContextTemplateID:          route.ContextTemplateID,
		SettingsName:               route.SettingsName,
		AuthorizedSecretIDs:        route.AuthorizedSecretIDs,
		AuthorizedSecretReferences: route.AuthorizedSecretReferences,
		Sandbox:                    route.Sandbox,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal route: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      r.secretName(route.SessionID),
			Namespace: r.namespace,
			Labels: map[string]string{
				LabelSessionRoute: "true",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SessionRouteSecretKey: data,
		},
	}
	secret.Labels["agentapi.proxy/session-route-user-id"] = services.SanitizeLabelValue(route.UserID)
	secret.Labels["agentapi.proxy/session-route-scope"] = services.SanitizeLabelValue(route.Scope)
	// A local route aliases the public session ID to the Kubernetes workload's
	// session ID. Label it with that runtime ID so the session manager's normal
	// label-based Secret sweep removes the route even if the route-specific
	// deletion callback fails. External-manager routes use the public session ID
	// because their runtime belongs to another manager and cluster.
	if route.ManagerID == "" && route.RemoteSessionID != "" {
		secret.Labels["agentapi.proxy/session-id"] = services.SanitizeLabelValue(route.RemoteSessionID)
	} else if route.ManagerID != "" {
		secret.Labels["agentapi.proxy/session-id"] = services.SanitizeLabelValue(route.SessionID)
	}
	if route.TeamID != "" {
		secret.Labels["agentapi.proxy/session-route-team-id-hash"] = services.HashTeamID(route.TeamID)
	}
	for key, value := range route.Tags {
		secret.Labels["agentapi.proxy/session-route-tag-"+services.SanitizeLabelKey(key)] = services.SanitizeLabelValue(value)
	}

	secrets := r.client.CoreV1().Secrets(r.namespace)
	var saved *corev1.Secret
	if route.Revision == nil {
		saved, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
		if errors.IsAlreadyExists(err) && route.ManagerID == "" && route.RemoteSessionID != "" {
			// The local allocation worker may retry completion after persisting
			// its alias. Reuse the same alias without overwriting changes to it.
			current, getErr := r.GetFresh(ctx, route.SessionID)
			if getErr != nil {
				return getErr
			}
			if current != nil && current.ManagerID == "" && current.RemoteSessionID == route.RemoteSessionID {
				return nil
			}
		}
	} else if rev := route.Revision; route.StatusUpdatedAt.Before(rev.StatusUpdatedAt) ||
		(route.Status != rev.Status && !rev.StatusUpdatedAt.IsZero() && route.StatusUpdatedAt.Equal(rev.StatusUpdatedAt)) {
		return errors.NewConflict(schema.GroupResource{Resource: "secrets"}, secret.Name,
			fmt.Errorf("session route status timestamp did not advance"))
	} else {
		// A conflict or NotFound invalidates this snapshot. Retrying it on a
		// different revision could discard a lifecycle transition.
		secret.ResourceVersion = rev.ResourceVersion
		saved, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	if err != nil {
		r.invalidateRoute(route.SessionID)
		return fmt.Errorf("save session route secret: %w", err)
	}
	route.Revision = &portrepos.SessionRouteRevision{
		ResourceVersion: saved.ResourceVersion, Status: route.Status, StatusUpdatedAt: route.StatusUpdatedAt,
	}
	r.cacheRoute(route)
	return nil
}

// Get retrieves routing information for the given session ID; returns nil, nil if not found
func (r *KubernetesSessionRouteRepository) Get(ctx context.Context, sessionID string) (*portrepos.SessionRoute, error) {
	if route, ok := r.cachedRoute(sessionID); ok {
		return route, nil
	}
	value, err, _ := r.loads.Do(sessionID, func() (interface{}, error) {
		if route, ok := r.cachedRoute(sessionID); ok {
			return route, nil
		}
		route, err := r.GetFresh(ctx, sessionID)
		if err == nil {
			r.cacheRoute(route)
		}
		return route, err
	})
	if err != nil || value == nil || value.(*portrepos.SessionRoute) == nil {
		return nil, err
	}
	return cloneSessionRoute(value.(*portrepos.SessionRoute)), nil
}

// GetSharedRoute reads the exact route for a session with a verified share grant.
func (r *KubernetesSessionRouteRepository) GetSharedRoute(ctx context.Context, sessionID string, grant auth.ShareRuntimeGrant) (*portrepos.SessionRoute, error) {
	if !grant.AllowsRoute(ctx, sessionID) {
		return nil, nil
	}
	ctx = authzscope.WithSessionRouteRead(ctx, r.namespace, r.secretName(sessionID))
	route, err := r.GetFresh(ctx, sessionID)
	if route != nil && (route.SessionID != sessionID || route.WorkloadIdentityProfile != "" || !grant.TargetMatches(route.UserID, route.Scope, route.TeamID)) {
		return nil, nil
	}
	return route, err
}

// GetFresh reads the authoritative routing state for a forwarding decision.
func (r *KubernetesSessionRouteRepository) GetFresh(ctx context.Context, sessionID string) (*portrepos.SessionRoute, error) {
	secret, err := telemetry.Operation(ctx, "repositories.SessionRoute.GetKubernetes", func(operationCtx context.Context) (*corev1.Secret, error) {
		return r.client.CoreV1().Secrets(r.namespace).Get(operationCtx, r.secretName(sessionID), metav1.GetOptions{})
	})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get session route secret: %w", err)
	}

	raw, ok := secret.Data[SessionRouteSecretKey]
	if !ok {
		return nil, fmt.Errorf("session route secret missing data key")
	}

	var rj routeJSON
	if err := json.Unmarshal(raw, &rj); err != nil {
		return nil, fmt.Errorf("failed to unmarshal route: %w", err)
	}
	if rj.SessionID != sessionID {
		return nil, fmt.Errorf("stored route does not match session %q", sessionID)
	}

	route := &portrepos.SessionRoute{
		Revision:         &portrepos.SessionRouteRevision{ResourceVersion: secret.ResourceVersion, Status: rj.Status, StatusUpdatedAt: rj.StatusUpdatedAt},
		SessionID:        rj.SessionID,
		RemoteSessionID:  rj.RemoteSessionID,
		ManagerID:        rj.ManagerID,
		HMACSecret:       rj.HMACSecret,
		Transport:        rj.Transport,
		RuntimeTokenHash: rj.RuntimeTokenHash,
		AllocationID:     rj.AllocationID, Generation: rj.Generation,
		UserID:                     rj.UserID,
		Scope:                      rj.Scope,
		TeamID:                     rj.TeamID,
		Pool:                       rj.Pool,
		WorkloadIdentityProfile:    rj.WorkloadIdentityProfile,
		WorkloadIdentityTeamID:     rj.WorkloadIdentityTeamID,
		Tags:                       rj.Tags,
		StartedAt:                  rj.StartedAt,
		AgentType:                  rj.AgentType,
		InitialMessage:             rj.InitialMessage,
		Annotations:                rj.Annotations,
		Status:                     rj.Status,
		StatusUpdatedAt:            rj.StatusUpdatedAt,
		ResumeRetried:              rj.ResumeRetried,
		LastSavedAt:                rj.LastSavedAt,
		ResumeFailure:              rj.ResumeFailure,
		LastSuspendedAt:            rj.LastSuspendedAt,
		DeletionRequestID:          rj.DeletionRequestID,
		ContextTemplateID:          rj.ContextTemplateID,
		SettingsName:               rj.SettingsName,
		AuthorizedSecretIDs:        rj.AuthorizedSecretIDs,
		AuthorizedSecretReferences: rj.AuthorizedSecretReferences,
		Sandbox:                    rj.Sandbox,
	}
	return route, nil
}

func (r *KubernetesSessionRouteRepository) cachedRoute(sessionID string) (*portrepos.SessionRoute, bool) {
	r.cacheMu.RLock()
	entry, ok := r.cache[sessionID]
	r.cacheMu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	return cloneSessionRoute(entry.route), true
}

func (r *KubernetesSessionRouteRepository) cacheRoute(route *portrepos.SessionRoute) {
	if route == nil {
		return
	}
	r.cacheMu.Lock()
	r.cache[route.SessionID] = cachedSessionRoute{route: cloneSessionRoute(route), expiresAt: time.Now().Add(sessionRouteCacheTTL)}
	if r.listCache != nil && time.Now().Before(r.listUntil) {
		updated := false
		for i, cached := range r.listCache {
			if cached.SessionID == route.SessionID {
				r.listCache[i] = cloneSessionRoute(route)
				updated = true
				break
			}
		}
		if !updated {
			r.listCache = append(r.listCache, cloneSessionRoute(route))
		}
	}
	r.cacheMu.Unlock()
}

func cloneSessionRoute(route *portrepos.SessionRoute) *portrepos.SessionRoute {
	if route == nil {
		return nil
	}
	clone := *route
	if route.Revision != nil {
		revision := *route.Revision
		clone.Revision = &revision
	}
	clone.Tags = maps.Clone(route.Tags)
	clone.AuthorizedSecretIDs = append([]string(nil), route.AuthorizedSecretIDs...)
	clone.AuthorizedSecretReferences = append([]entities.ProfileSecretReference(nil), route.AuthorizedSecretReferences...)
	if route.Sandbox != nil {
		sandbox := *route.Sandbox
		clone.Sandbox = &sandbox
	}
	return &clone
}

// List retrieves all session routes; if userID is non-empty, only routes for that user are returned
func (r *KubernetesSessionRouteRepository) List(ctx context.Context, userID string) ([]*portrepos.SessionRoute, error) {
	routes, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	return filterAndCloneSessionRoutes(routes, userID), nil
}

// ListFiltered uses labels written with each route so SlackBot reuse does not
// deserialize every session route in the cluster.
func (r *KubernetesSessionRouteRepository) ListFiltered(ctx context.Context, filter portrepos.SessionRouteFilter) ([]*portrepos.SessionRoute, error) {
	selectors := []string{LabelSessionRoute + "=true"}
	if filter.UserID != "" {
		selectors = append(selectors, "agentapi.proxy/session-route-user-id="+services.SanitizeLabelValue(filter.UserID))
	}
	if filter.Scope != "" {
		selectors = append(selectors, "agentapi.proxy/session-route-scope="+services.SanitizeLabelValue(filter.Scope))
	}
	if filter.TeamID != "" {
		selectors = append(selectors, "agentapi.proxy/session-route-team-id-hash="+services.HashTeamID(filter.TeamID))
	}
	keys := make([]string, 0, len(filter.Tags))
	for key := range filter.Tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		selectors = append(selectors, "agentapi.proxy/session-route-tag-"+services.SanitizeLabelKey(key)+"="+services.SanitizeLabelValue(filter.Tags[key]))
	}
	if filter.TeamID != "" || len(filter.TeamIDs) == 0 {
		return r.listFilteredWithSelectors(ctx, selectors)
	}

	// Kubernetes label selectors do not support OR. Issue one indexed query per
	// authorized team so cost is independent of routes belonging to other teams.
	routes := make([]*portrepos.SessionRoute, 0)
	seen := make(map[string]struct{})
	for _, teamID := range filter.TeamIDs {
		teamSelectors := append(append([]string(nil), selectors...),
			"agentapi.proxy/session-route-team-id-hash="+services.HashTeamID(teamID))
		matched, err := r.listFilteredWithSelectors(ctx, teamSelectors)
		if err != nil {
			return nil, err
		}
		for _, route := range matched {
			if _, ok := seen[route.SessionID]; ok {
				continue
			}
			seen[route.SessionID] = struct{}{}
			routes = append(routes, route)
		}
	}
	return routes, nil
}

func (r *KubernetesSessionRouteRepository) listFilteredWithSelectors(ctx context.Context, selectors []string) ([]*portrepos.SessionRoute, error) {
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: strings.Join(selectors, ",")})
	if err != nil {
		return nil, fmt.Errorf("failed to list filtered session route secrets: %w", err)
	}
	return decodeSessionRoutes(secrets.Items), nil
}

func (r *KubernetesSessionRouteRepository) list(ctx context.Context) ([]*portrepos.SessionRoute, error) {
	if routes, ok := r.cachedList(); ok {
		return routes, nil
	}
	value, err, _ := r.listLoad.Do("all", func() (interface{}, error) {
		if routes, ok := r.cachedList(); ok {
			return routes, nil
		}
		return r.loadList(ctx)
	})
	if err != nil {
		return nil, err
	}
	return cloneSessionRoutes(value.([]*portrepos.SessionRoute)), nil
}

func (r *KubernetesSessionRouteRepository) loadList(ctx context.Context) ([]*portrepos.SessionRoute, error) {
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: LabelSessionRoute + "=true",
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list session route secrets: %w", err)
	}

	routes := decodeSessionRoutes(secrets.Items)
	r.cacheMu.Lock()
	r.listCache = cloneSessionRoutes(routes)
	r.listUntil = time.Now().Add(sessionRouteCacheTTL)
	r.cacheMu.Unlock()
	return routes, nil
}

func decodeSessionRoutes(secrets []corev1.Secret) []*portrepos.SessionRoute {
	routes := make([]*portrepos.SessionRoute, 0, len(secrets))
	for i := range secrets {
		secret := &secrets[i]
		raw, ok := secret.Data[SessionRouteSecretKey]
		if !ok {
			continue
		}
		var rj routeJSON
		if err := json.Unmarshal(raw, &rj); err != nil {
			continue
		}
		routes = append(routes, &portrepos.SessionRoute{
			Revision:         &portrepos.SessionRouteRevision{ResourceVersion: secret.ResourceVersion, Status: rj.Status, StatusUpdatedAt: rj.StatusUpdatedAt},
			SessionID:        rj.SessionID,
			RemoteSessionID:  rj.RemoteSessionID,
			ManagerID:        rj.ManagerID,
			HMACSecret:       rj.HMACSecret,
			Transport:        rj.Transport,
			RuntimeTokenHash: rj.RuntimeTokenHash,
			AllocationID:     rj.AllocationID, Generation: rj.Generation,
			UserID:                     rj.UserID,
			Scope:                      rj.Scope,
			TeamID:                     rj.TeamID,
			Pool:                       rj.Pool,
			WorkloadIdentityProfile:    rj.WorkloadIdentityProfile,
			WorkloadIdentityTeamID:     rj.WorkloadIdentityTeamID,
			Tags:                       rj.Tags,
			StartedAt:                  rj.StartedAt,
			AgentType:                  rj.AgentType,
			InitialMessage:             rj.InitialMessage,
			Annotations:                rj.Annotations,
			Status:                     rj.Status,
			StatusUpdatedAt:            rj.StatusUpdatedAt,
			ResumeRetried:              rj.ResumeRetried,
			LastSavedAt:                rj.LastSavedAt,
			ResumeFailure:              rj.ResumeFailure,
			LastSuspendedAt:            rj.LastSuspendedAt,
			DeletionRequestID:          rj.DeletionRequestID,
			ContextTemplateID:          rj.ContextTemplateID,
			SettingsName:               rj.SettingsName,
			AuthorizedSecretIDs:        rj.AuthorizedSecretIDs,
			AuthorizedSecretReferences: rj.AuthorizedSecretReferences,
			Sandbox:                    rj.Sandbox,
		})
	}
	return cloneSessionRoutes(routes)
}

func (r *KubernetesSessionRouteRepository) cachedList() ([]*portrepos.SessionRoute, bool) {
	r.cacheMu.RLock()
	defer r.cacheMu.RUnlock()
	if r.listCache == nil || time.Now().After(r.listUntil) {
		return nil, false
	}
	return cloneSessionRoutes(r.listCache), true
}

func cloneSessionRoutes(routes []*portrepos.SessionRoute) []*portrepos.SessionRoute {
	clones := make([]*portrepos.SessionRoute, 0, len(routes))
	for _, route := range routes {
		clones = append(clones, cloneSessionRoute(route))
	}
	return clones
}

func filterAndCloneSessionRoutes(routes []*portrepos.SessionRoute, userID string) []*portrepos.SessionRoute {
	filtered := make([]*portrepos.SessionRoute, 0, len(routes))
	for _, route := range routes {
		if userID == "" || route.UserID == userID {
			filtered = append(filtered, cloneSessionRoute(route))
		}
	}
	return filtered
}

// Delete removes the routing information for the given session ID
func (r *KubernetesSessionRouteRepository) Delete(ctx context.Context, sessionID string) error {
	err := r.client.CoreV1().Secrets(r.namespace).Delete(ctx, r.secretName(sessionID), metav1.DeleteOptions{})
	if err != nil && !errors.IsNotFound(err) {
		r.invalidateRoute(sessionID)
		return fmt.Errorf("failed to delete session route secret: %w", err)
	}
	r.removeCachedRoute(sessionID)
	return nil
}

func (r *KubernetesSessionRouteRepository) invalidateRoute(sessionID string) {
	r.cacheMu.Lock()
	delete(r.cache, sessionID)
	r.listCache = nil
	r.listUntil = time.Time{}
	r.cacheMu.Unlock()
}

func (r *KubernetesSessionRouteRepository) removeCachedRoute(sessionID string) {
	r.cacheMu.Lock()
	delete(r.cache, sessionID)
	if r.listCache != nil && time.Now().Before(r.listUntil) {
		for i, route := range r.listCache {
			if route.SessionID == sessionID {
				r.listCache = append(r.listCache[:i], r.listCache[i+1:]...)
				break
			}
		}
	}
	r.cacheMu.Unlock()
}

// DeleteRunnerRoute keeps delayed runner cleanup from deleting a replacement route.
func (r *KubernetesSessionRouteRepository) DeleteRunnerRoute(ctx context.Context, expected *portrepos.SessionRoute) error {
	current, err := r.GetFresh(ctx, expected.SessionID)
	if err != nil || current == nil {
		return err
	}
	if current.SessionID != expected.SessionID || current.UserID != expected.UserID || current.TeamID != expected.TeamID || current.Scope != expected.Scope || current.AllocationID != expected.AllocationID || current.DeletionRequestID != expected.DeletionRequestID || current.ManagerID != expected.ManagerID || current.RemoteSessionID != expected.RemoteSessionID || current.Generation != expected.Generation || current.Revision == nil || expected.Revision == nil || expected.Revision.ResourceVersion != current.Revision.ResourceVersion {
		return fmt.Errorf("runner route changed")
	}
	options := metav1.DeleteOptions{}
	if version := current.Revision.ResourceVersion; version != "" {
		options.Preconditions = &metav1.Preconditions{ResourceVersion: &version}
	}
	err = r.client.CoreV1().Secrets(r.namespace).Delete(ctx, r.secretName(current.SessionID), options)
	r.invalidateRoute(current.SessionID)
	if errors.IsNotFound(err) {
		return nil
	}
	return err
}

// NotificationRecipient reads a single personal route. Never pass the
// privileged context, runtime credentials or settings to the caller.
func (r *KubernetesSessionRouteRepository) NotificationRecipient(ctx context.Context, id string, grant auth.NotificationRouteGrant) (*portrepos.SessionRoute, error) {
	if !grant.Matches(ctx, id) || len(SessionRouteSecretPrefix)+len(id) > 253 {
		return nil, nil
	}
	point := authzscope.WithSessionRouteRead(ctx, r.namespace, r.secretName(id))
	route, err := r.GetFresh(point, id)
	if err != nil || route == nil {
		return nil, err
	}
	if !grant.Matches(ctx, id) || route.SessionID != id || route.UserID == "" || route.TeamID != "" || (route.Scope != "" && route.Scope != string(entities.ScopeUser)) {
		return nil, nil
	}
	return &portrepos.SessionRoute{
		SessionID: id, UserID: route.UserID, Scope: route.Scope, InitialMessage: route.InitialMessage,
		StartedAt: route.StartedAt, AllocationID: route.AllocationID, Generation: route.Generation,
		ManagerID: route.ManagerID, RemoteSessionID: route.RemoteSessionID, Pool: route.Pool,
		DeletionRequestID: route.DeletionRequestID,
	}, nil
}
