package controllers

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	oneTimeSecretResourceLabel   = "agentapi.proxy/one-time-secret"
	oneTimeSecretPrefix          = "agentapi-ots-"
	oneTimeSecretValueKey        = "value"
	oneTimeSecretSessionID       = "agentapi.proxy/session-id"
	oneTimeSecretExpiresAt       = "agentapi.proxy/expires-at"
	oneTimeSecretConsumedAt      = "agentapi.proxy/consumed-at"
	oneTimeSecretSessionHash     = "agentapi.proxy/session-hash"
	oneTimeSecretID              = "agentapi.proxy/secret-id"
	defaultOneTimeSecretLifetime = 10 * time.Minute
	maxOneTimeSecretLifetime     = time.Hour
	maxOneTimeSecretBytes        = 64 << 10
)

type sessionSecretManager interface {
	GetSession(id string) entities.Session
}

type SessionSecretController struct {
	client    kubernetes.Interface
	namespace string
	manager   sessionSecretManager
	routes    portrepos.SessionRouteRepository
	settings  portrepos.SettingsRepository
	now       func() time.Time
}

func NewSessionSecretController(client kubernetes.Interface, namespace string, manager sessionSecretManager, routes portrepos.SessionRouteRepository, settings ...portrepos.SettingsRepository) *SessionSecretController {
	controller := &SessionSecretController{client: client, namespace: namespace, manager: manager, routes: routes, now: time.Now}
	if len(settings) > 0 {
		controller.settings = settings[0]
	}
	return controller
}

// GetAuthorized returns one value from a settings Secret explicitly selected
// by the session profile. The runtime bearer token authenticates the session;
// the server-resolved route capability authorizes the resource.
func (c *SessionSecretController) GetAuthorized(ctx echo.Context) error {
	grant, ok := c.sessionSecretAccess(ctx, entities.PermissionSettingsSecretUse)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	if c.settings == nil || len(grant.refs) == 0 {
		return ctx.NoContent(http.StatusNotFound)
	}
	secretID := ctx.Param("secretId")
	key := ctx.QueryParam("key")
	if key == "" {
		return ctx.NoContent(http.StatusBadRequest)
	}
	for settingsName := range grant.refs {
		if !grant.matches(ctx, settingsName, secretID, entities.PermissionSettingsSecretUse) {
			continue
		}
		settings, err := c.settings.FindByName(ctx.Request().Context(), settingsName)
		if err != nil || settings == nil || settings.Name() != settingsName {
			continue
		}
		for _, secret := range settings.SecretSettings() {
			if secret.ID != secretID {
				continue
			}
			value, exists := secret.Values[key]
			if !exists {
				return ctx.NoContent(http.StatusNotFound)
			}
			ctx.Response().Header().Set("Cache-Control", "no-store")
			return ctx.JSON(http.StatusOK, map[string]string{"value": value})
		}
	}
	return ctx.NoContent(http.StatusNotFound)
}

// ListAuthorized returns metadata for settings Secrets explicitly selected by
// the session profile. Values and projections are never included.
func (c *SessionSecretController) ListAuthorized(ctx echo.Context) error {
	grant, ok := c.sessionSecretAccess(ctx, entities.PermissionSettingsSecretList)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	if c.settings == nil || len(grant.refs) == 0 {
		return ctx.NoContent(http.StatusNotFound)
	}
	type authorizedSecretMetadata struct {
		ID   string   `json:"id"`
		Name string   `json:"name"`
		Keys []string `json:"keys"`
	}
	result := make([]authorizedSecretMetadata, 0)
	for settingsName := range grant.refs {
		settings, err := c.settings.FindByName(ctx.Request().Context(), settingsName)
		if err != nil || settings == nil || settings.Name() != settingsName {
			continue
		}
		for _, secret := range settings.SecretSettings() {
			if !grant.matches(ctx, settings.Name(), secret.ID, entities.PermissionSettingsSecretList) {
				continue
			}
			keys := make([]string, 0, len(secret.Values))
			for key := range secret.Values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			result = append(result, authorizedSecretMetadata{ID: secret.ID, Name: secret.Name, Keys: keys})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]interface{}{"secrets": result})
}

// sessionSecretGrant is minted only after validating the control token or
// direct runtime generation against a live session and its saved references.
type sessionSecretGrant struct {
	request   *http.Request
	sessionID string
	op        entities.Permission
	refs      map[string]map[string]struct{}
}

func (c *SessionSecretController) sessionSecretAccess(ctx echo.Context, op entities.Permission) (sessionSecretGrant, bool) {
	id := ctx.Param("sessionId")
	refs, ok := c.authorizedSettingsSecrets(ctx, id)
	if !ok || id == "" || ctx.Request().Context().Err() != nil {
		return sessionSecretGrant{}, false
	}
	return sessionSecretGrant{ctx.Request(), id, op, refs}, true
}

func (g sessionSecretGrant) matches(ctx echo.Context, owner, id string, op entities.Permission) bool {
	_, ok := g.refs[owner][id]
	return ok && ctx.Request() == g.request && ctx.Request().Context().Err() == nil && ctx.Param("sessionId") == g.sessionID && g.op == op
}

func (c *SessionSecretController) authorizedSettingsSecrets(ctx echo.Context, sessionID string) (map[string]map[string]struct{}, bool) {
	header := ctx.Request().Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return nil, false
	}
	token := strings.TrimPrefix(header, "Bearer ")
	if validator, ok := c.manager.(interface{ ValidateSessionControlToken(string, string) bool }); ok && validator.ValidateSessionControlToken(sessionID, token) {
		session := c.manager.GetSession(sessionID)
		withRequest, hasRequest := session.(interface {
			Request() *entities.RunServerRequest
		})
		if session == nil || !sessionAllowsSecretAccess(session.Status()) || !hasRequest || withRequest.Request() == nil {
			return nil, false
		}
		req := withRequest.Request()
		settingsName := req.UserID
		if req.SettingsTeamID != "" {
			settingsName = req.SettingsTeamID
		} else if req.Scope == entities.ScopeTeam && req.TeamID != "" {
			settingsName = req.TeamID
		}
		return secretReferenceSet(req.ProfileSecretReferences, settingsName, req.ProfileSecretIDs), true
	}
	if c.routes == nil {
		return nil, false
	}
	route, err := c.routes.Get(ctx.Request().Context(), sessionID)
	if err != nil || route == nil || route.Transport != portrepos.SessionRouteTransportDirectRuntime || route.RuntimeTokenHash == "" || !sessionAllowsSecretAccess(route.Status) {
		return nil, false
	}
	generation, err := strconv.ParseInt(ctx.QueryParam("generation"), 10, 64)
	if err != nil || generation != route.Generation {
		return nil, false
	}
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(route.RuntimeTokenHash)) != 1 {
		return nil, false
	}
	return secretReferenceSet(route.AuthorizedSecretReferences, route.SettingsName, route.AuthorizedSecretIDs), true
}

func secretReferenceSet(refs []entities.ProfileSecretReference, legacySettingsName string, legacyIDs []string) map[string]map[string]struct{} {
	result := make(map[string]map[string]struct{})
	if len(refs) == 0 && legacySettingsName != "" {
		refs = make([]entities.ProfileSecretReference, 0, len(legacyIDs))
		for _, id := range legacyIDs {
			refs = append(refs, entities.ProfileSecretReference{SettingsName: legacySettingsName, SecretID: id})
		}
	}
	for _, ref := range refs {
		if ref.SettingsName == "" || ref.SecretID == "" {
			continue
		}
		if result[ref.SettingsName] == nil {
			result[ref.SettingsName] = make(map[string]struct{})
		}
		result[ref.SettingsName][ref.SecretID] = struct{}{}
	}
	return result
}

// sessionAllowsSecretAccess keeps launch and resume bootstrap available while
// fencing credentials retained by a suspended or terminal session. An empty
// status is accepted for legacy routes until their first runtime report.
func sessionAllowsSecretAccess(status string) bool {
	switch status {
	case "suspending", "suspended", "terminating", "terminated", "stopped", "error", "timeout":
		return false
	default:
		return true
	}
}

// Create registers a short-lived value for a running session. The value is
// deliberately omitted from the response and cannot be listed through this API.
func (c *SessionSecretController) Create(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	ownerID, scope, teamID, found, err := c.sessionOwner(ctx, sessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to look up session")
	}
	if !found {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || !authz.CanAccessResource(ownerID, scope, teamID) {
		return echo.NewHTTPError(http.StatusForbidden, "you don't have permission to access this session")
	}

	var input struct {
		Value            string `json:"value"`
		ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty"`
	}
	if err := ctx.Bind(&input); err != nil || input.Value == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "value is required")
	}
	if len(input.Value) > maxOneTimeSecretBytes {
		return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "value exceeds 64 KiB")
	}
	lifetime := defaultOneTimeSecretLifetime
	if input.ExpiresInSeconds != 0 {
		lifetime = time.Duration(input.ExpiresInSeconds) * time.Second
		if lifetime <= 0 || lifetime > maxOneTimeSecretLifetime {
			return echo.NewHTTPError(http.StatusBadRequest, "expires_in_seconds must be between 1 and 3600")
		}
	}

	id := uuid.NewString()
	expiresAt := c.now().UTC().Add(lifetime)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      oneTimeSecretName(sessionID, id),
			Namespace: c.namespace,
			Labels: map[string]string{
				oneTimeSecretResourceLabel: "true",
				oneTimeSecretSessionHash:   oneTimeSecretSessionLabel(sessionID),
			},
			Annotations: map[string]string{
				oneTimeSecretSessionID: sessionID,
				oneTimeSecretExpiresAt: expiresAt.Format(time.RFC3339Nano),
				oneTimeSecretID:        id,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{oneTimeSecretValueKey: []byte(input.Value)},
	}
	if _, err := c.client.CoreV1().Secrets(c.namespace).Create(ctx.Request().Context(), secret, metav1.CreateOptions{}); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to register secret")
	}
	return ctx.JSON(http.StatusCreated, map[string]interface{}{
		"secret_id":  id,
		"expires_at": expiresAt,
		"local_url":  "http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock/one-time-secrets/" + id,
	})
}

// List returns metadata for the session's registered secrets without exposing
// their values. This lets human clients reauthorize a consumed secret without
// retaining its ID in browser storage.
func (c *SessionSecretController) List(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	ownerID, scope, teamID, found, err := c.sessionOwner(ctx, sessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to look up session")
	}
	if !found {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || !authz.CanAccessResource(ownerID, scope, teamID) {
		return echo.NewHTTPError(http.StatusForbidden, "you don't have permission to access this session")
	}

	items, err := c.client.CoreV1().Secrets(c.namespace).List(ctx.Request().Context(), metav1.ListOptions{
		LabelSelector: oneTimeSecretResourceLabel + "=true," + oneTimeSecretSessionHash + "=" + oneTimeSecretSessionLabel(sessionID),
	})
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to list secrets")
	}
	sort.Slice(items.Items, func(i, j int) bool {
		return items.Items[i].CreationTimestamp.After(items.Items[j].CreationTimestamp.Time)
	})

	result := make([]map[string]interface{}, 0, len(items.Items))
	for i := range items.Items {
		secret := &items.Items[i]
		id := secret.Annotations[oneTimeSecretID]
		if secret.Annotations[oneTimeSecretSessionID] != sessionID || id == "" {
			continue
		}
		expiresAt, parseErr := time.Parse(time.RFC3339Nano, secret.Annotations[oneTimeSecretExpiresAt])
		status := "pending"
		consumedAt := secret.Annotations[oneTimeSecretConsumedAt]
		if consumedAt != "" {
			status = "consumed"
		} else if parseErr != nil || !c.now().Before(expiresAt) {
			status = "expired"
		}
		entry := map[string]interface{}{
			"secret_id":  id,
			"status":     status,
			"created_at": secret.CreationTimestamp.Time,
			"expires_at": expiresAt,
		}
		if consumedAt != "" {
			entry["consumed_at"] = consumedAt
		}
		result = append(result, entry)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]interface{}{"secrets": result})
}

// Reauthorize permits one more retrieval of a previously consumed secret. The
// caller never sends or receives the value; it remains in the Kubernetes Secret.
func (c *SessionSecretController) Reauthorize(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	ownerID, scope, teamID, found, err := c.sessionOwner(ctx, sessionID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to look up session")
	}
	if !found {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || !authz.CanAccessResource(ownerID, scope, teamID) {
		return echo.NewHTTPError(http.StatusForbidden, "you don't have permission to access this session")
	}

	var input struct {
		ExpiresInSeconds int64 `json:"expires_in_seconds,omitempty"`
	}
	if err := ctx.Bind(&input); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	lifetime := defaultOneTimeSecretLifetime
	if input.ExpiresInSeconds != 0 {
		lifetime = time.Duration(input.ExpiresInSeconds) * time.Second
		if lifetime <= 0 || lifetime > maxOneTimeSecretLifetime {
			return echo.NewHTTPError(http.StatusBadRequest, "expires_in_seconds must be between 1 and 3600")
		}
	}

	secrets := c.client.CoreV1().Secrets(c.namespace)
	secret, err := secrets.Get(ctx.Request().Context(), oneTimeSecretName(sessionID, ctx.Param("secretId")), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to look up secret")
	}
	if secret.Annotations[oneTimeSecretSessionID] != sessionID {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	if secret.Annotations[oneTimeSecretConsumedAt] == "" {
		return echo.NewHTTPError(http.StatusConflict, "secret has not been consumed")
	}
	if _, ok := secret.Data[oneTimeSecretValueKey]; !ok {
		return echo.NewHTTPError(http.StatusGone, "secret value is no longer available")
	}

	expiresAt := c.now().UTC().Add(lifetime)
	delete(secret.Annotations, oneTimeSecretConsumedAt)
	secret.Annotations[oneTimeSecretExpiresAt] = expiresAt.Format(time.RFC3339Nano)
	if _, err := secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{}); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to reauthorize secret")
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"secret_id":  ctx.Param("secretId"),
		"expires_at": expiresAt,
		"local_url":  "http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock/one-time-secrets/" + ctx.Param("secretId"),
	})
}

// Consume returns the value once per human authorization. Marking it consumed
// uses Kubernetes resource version compare-and-swap, so concurrent callers
// cannot both succeed.
func (c *SessionSecretController) Consume(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	if !c.authorizeSession(ctx, sessionID) {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	name := oneTimeSecretName(sessionID, ctx.Param("secretId"))
	secrets := c.client.CoreV1().Secrets(c.namespace)
	secret, err := secrets.Get(ctx.Request().Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return ctx.NoContent(http.StatusNotFound)
	}
	if err != nil {
		return ctx.NoContent(http.StatusServiceUnavailable)
	}
	if secret.Annotations[oneTimeSecretSessionID] != sessionID || secret.Annotations[oneTimeSecretConsumedAt] != "" {
		return ctx.NoContent(http.StatusNotFound)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, secret.Annotations[oneTimeSecretExpiresAt])
	if err != nil || !c.now().Before(expiresAt) {
		secret.Annotations[oneTimeSecretConsumedAt] = c.now().UTC().Format(time.RFC3339Nano)
		_, _ = secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{})
		return ctx.NoContent(http.StatusGone)
	}
	value, ok := secret.Data[oneTimeSecretValueKey]
	if !ok {
		return ctx.NoContent(http.StatusNotFound)
	}
	secret.Annotations[oneTimeSecretConsumedAt] = c.now().UTC().Format(time.RFC3339Nano)
	_, err = secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return ctx.NoContent(http.StatusNotFound)
	}
	if err != nil {
		return ctx.NoContent(http.StatusServiceUnavailable)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]string{"value": string(value)})
}

// ConsumeNext returns the oldest unconsumed value for the session. Callers do
// not need to know the server-generated secret ID.
func (c *SessionSecretController) ConsumeNext(ctx echo.Context) error {
	sessionID := ctx.Param("sessionId")
	if !c.authorizeSession(ctx, sessionID) {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	secrets := c.client.CoreV1().Secrets(c.namespace)
	for attempts := 0; attempts < 5; attempts++ {
		items, err := secrets.List(ctx.Request().Context(), metav1.ListOptions{LabelSelector: oneTimeSecretResourceLabel + "=true," + oneTimeSecretSessionHash + "=" + oneTimeSecretSessionLabel(sessionID)})
		if err != nil {
			return ctx.NoContent(http.StatusServiceUnavailable)
		}
		sort.Slice(items.Items, func(i, j int) bool {
			if items.Items[i].CreationTimestamp.Equal(&items.Items[j].CreationTimestamp) {
				return items.Items[i].Name < items.Items[j].Name
			}
			return items.Items[i].CreationTimestamp.Before(&items.Items[j].CreationTimestamp)
		})
		conflicted := false
		for i := range items.Items {
			secret := &items.Items[i]
			if secret.Annotations[oneTimeSecretSessionID] != sessionID || secret.Annotations[oneTimeSecretConsumedAt] != "" {
				continue
			}
			expiresAt, err := time.Parse(time.RFC3339Nano, secret.Annotations[oneTimeSecretExpiresAt])
			if err != nil || !c.now().Before(expiresAt) {
				secret.Annotations[oneTimeSecretConsumedAt] = c.now().UTC().Format(time.RFC3339Nano)
				_, _ = secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{})
				continue
			}
			value, ok := secret.Data[oneTimeSecretValueKey]
			if !ok {
				continue
			}
			secret.Annotations[oneTimeSecretConsumedAt] = c.now().UTC().Format(time.RFC3339Nano)
			_, err = secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{})
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				conflicted = true
				break
			}
			if err != nil {
				return ctx.NoContent(http.StatusServiceUnavailable)
			}
			ctx.Response().Header().Set("Cache-Control", "no-store")
			return ctx.JSON(http.StatusOK, map[string]string{"value": string(value)})
		}
		if !conflicted {
			return ctx.NoContent(http.StatusNotFound)
		}
	}
	return ctx.NoContent(http.StatusNotFound)
}

func (c *SessionSecretController) sessionOwner(ctx echo.Context, sessionID string) (string, string, string, bool, error) {
	if c.manager != nil {
		if session := c.manager.GetSession(sessionID); session != nil {
			return session.UserID(), string(session.Scope()), session.TeamID(), true, nil
		}
	}
	if c.routes != nil {
		route, err := c.routes.Get(ctx.Request().Context(), sessionID)
		if err != nil {
			return "", "", "", false, err
		}
		if route != nil {
			return route.UserID, route.Scope, route.TeamID, true, nil
		}
	}
	return "", "", "", false, nil
}

func (c *SessionSecretController) authorizeSession(ctx echo.Context, sessionID string) bool {
	header := ctx.Request().Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return false
	}
	token := strings.TrimPrefix(header, "Bearer ")
	if validator, ok := c.manager.(interface{ ValidateSessionControlToken(string, string) bool }); ok && validator.ValidateSessionControlToken(sessionID, token) {
		return c.manager.GetSession(sessionID) != nil
	}
	if c.routes == nil {
		return false
	}
	route, err := c.routes.Get(ctx.Request().Context(), sessionID)
	if err != nil || route == nil || route.Transport != portrepos.SessionRouteTransportDirectRuntime || route.RuntimeTokenHash == "" {
		return false
	}
	generation, err := strconv.ParseInt(ctx.QueryParam("generation"), 10, 64)
	if err != nil || generation != route.Generation {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(route.RuntimeTokenHash)) == 1
}

func oneTimeSecretName(sessionID, id string) string {
	digest := sha256.Sum256([]byte(sessionID + "\x00" + id))
	return oneTimeSecretPrefix + hex.EncodeToString(digest[:])
}

func oneTimeSecretSessionLabel(sessionID string) string {
	digest := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(digest[:16])
}
