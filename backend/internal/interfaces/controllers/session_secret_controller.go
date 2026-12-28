package controllers

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	runnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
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
	runners   runnercore.Store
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
	grant, ok := issueRuntime[getSettingsSecret](c, ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	return c.getAuthorizedWithGrant(ctx, grant)
}

func (c *SessionSecretController) getAuthorizedWithGrant(ctx echo.Context, grant secretGrant[getSettingsSecret]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	authorized := grant.refs
	if c.settings == nil || len(authorized) == 0 {
		return ctx.NoContent(http.StatusNotFound)
	}
	secretID, key := grant.id, grant.key
	if key == "" {
		return ctx.NoContent(http.StatusBadRequest)
	}
	for settingsName, allowedIDs := range authorized {
		if _, allowed := allowedIDs[secretID]; !allowed {
			continue
		}
		settings, err := c.settings.FindByName(settingsaccess.Secret(ctx.Request().Context(), settingsName), settingsName)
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
			if !runtimeCurrent(c, ctx, grant) {
				return ctx.NoContent(http.StatusUnauthorized)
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
	grant, ok := issueRuntime[listSettingsSecrets](c, ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	return c.listAuthorizedWithGrant(ctx, grant)
}

func (c *SessionSecretController) listAuthorizedWithGrant(ctx echo.Context, grant secretGrant[listSettingsSecrets]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	authorized := grant.refs
	if c.settings == nil || len(authorized) == 0 {
		return ctx.NoContent(http.StatusNotFound)
	}
	type authorizedSecretMetadata struct {
		ID   string   `json:"id"`
		Name string   `json:"name"`
		Keys []string `json:"keys"`
	}
	result := make([]authorizedSecretMetadata, 0)
	for settingsName, allowedIDs := range authorized {
		settings, err := c.settings.FindByName(settingsaccess.Secret(ctx.Request().Context(), settingsName), settingsName)
		if err != nil || settings == nil || settings.Name() != settingsName {
			continue
		}
		for _, secret := range settings.SecretSettings() {
			if _, allowed := allowedIDs[secret.ID]; !allowed {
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
	if !runtimeCurrent(c, ctx, grant) {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]interface{}{"secrets": result})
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
	grant, err := issueHuman[createSecret](c, ctx)
	if err != nil {
		return err
	}
	return c.createWithGrant(ctx, grant)
}

func (c *SessionSecretController) createWithGrant(ctx echo.Context, grant secretGrant[createSecret]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	sessionID := grant.target.Session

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
		if input.ExpiresInSeconds < 1 || input.ExpiresInSeconds > int64(maxOneTimeSecretLifetime/time.Second) {
			return echo.NewHTTPError(http.StatusBadRequest, "expires_in_seconds must be between 1 and 3600")
		}
		lifetime = time.Duration(input.ExpiresInSeconds) * time.Second
	}

	id := uuid.NewString()
	expiresAt := c.now().UTC().Add(lifetime)
	write := oneTimeWrite[createSecret]{grant: grant, expires: expiresAt, id: id}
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
				oneTimeBinding:         grant.target.binding(),
				oneTimeSecretExpiresAt: expiresAt.Format(time.RFC3339Nano),
				oneTimeSecretID:        id,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{oneTimeSecretValueKey: []byte(input.Value)},
	}
	if !write.current(c, ctx, secret) {
		return echo.NewHTTPError(http.StatusConflict)
	}
	if _, err := c.client.CoreV1().Secrets(c.namespace).Create(ctx.Request().Context(), secret, metav1.CreateOptions{}); err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to register secret")
	}
	if !humanCurrent(c, ctx, grant) {
		return echo.NewHTTPError(http.StatusConflict)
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
	grant, err := issueHuman[listSecrets](c, ctx)
	if err != nil {
		return err
	}
	return c.listWithGrant(ctx, grant)
}

func (c *SessionSecretController) listWithGrant(ctx echo.Context, grant secretGrant[listSecrets]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	sessionID := grant.target.Session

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
		if !grant.owns(secret) || id == "" {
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
	if !humanCurrent(c, ctx, grant) {
		return echo.NewHTTPError(http.StatusConflict)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]interface{}{"secrets": result})
}

// Reauthorize permits one more retrieval of a previously consumed secret. The
// caller never sends or receives the value; it remains in the Kubernetes Secret.
func (c *SessionSecretController) Reauthorize(ctx echo.Context) error {
	grant, err := issueHuman[reauthorizeSecret](c, ctx)
	if err != nil {
		return err
	}
	return c.reauthorizeWithGrant(ctx, grant)
}

func (c *SessionSecretController) reauthorizeWithGrant(ctx echo.Context, grant secretGrant[reauthorizeSecret]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	sessionID := grant.target.Session

	var input struct {
		ExpiresInSeconds int64 `json:"expires_in_seconds,omitempty"`
	}
	if err := ctx.Bind(&input); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	lifetime := defaultOneTimeSecretLifetime
	if input.ExpiresInSeconds != 0 {
		if input.ExpiresInSeconds < 1 || input.ExpiresInSeconds > int64(maxOneTimeSecretLifetime/time.Second) {
			return echo.NewHTTPError(http.StatusBadRequest, "expires_in_seconds must be between 1 and 3600")
		}
		lifetime = time.Duration(input.ExpiresInSeconds) * time.Second
	}

	secrets := c.client.CoreV1().Secrets(c.namespace)
	secret, err := secrets.Get(ctx.Request().Context(), oneTimeSecretName(sessionID, ctx.Param("secretId")), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to look up secret")
	}
	if !grant.owns(secret) {
		return echo.NewHTTPError(http.StatusNotFound, "secret not found")
	}
	if secret.Annotations[oneTimeSecretConsumedAt] == "" {
		return echo.NewHTTPError(http.StatusConflict, "secret has not been consumed")
	}
	if _, ok := secret.Data[oneTimeSecretValueKey]; !ok {
		return echo.NewHTTPError(http.StatusGone, "secret value is no longer available")
	}

	expiresAt := c.now().UTC().Add(lifetime)
	write := oneTimeWrite[reauthorizeSecret]{grant: grant, expires: expiresAt, id: grant.id, uid: string(secret.UID), revision: secret.ResourceVersion}
	delete(secret.Annotations, oneTimeSecretConsumedAt)
	secret.Annotations[oneTimeSecretExpiresAt] = expiresAt.Format(time.RFC3339Nano)
	if !write.current(c, ctx, secret) {
		return echo.NewHTTPError(http.StatusConflict)
	}
	if _, err := secrets.Update(ctx.Request().Context(), secret, metav1.UpdateOptions{}); apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return echo.ErrConflict
	} else if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to reauthorize secret")
	}
	if !humanCurrent(c, ctx, grant) {
		return echo.NewHTTPError(http.StatusConflict)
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
	grant, ok := issueRuntime[consumeSecret](c, ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	return c.consumeWithGrant(ctx, grant)
}

func (c *SessionSecretController) consumeWithGrant(ctx echo.Context, grant secretGrant[consumeSecret]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	sessionID := grant.target.Session
	name := oneTimeSecretName(sessionID, ctx.Param("secretId"))
	secrets := c.client.CoreV1().Secrets(c.namespace)
	secret, err := secrets.Get(ctx.Request().Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return ctx.NoContent(http.StatusNotFound)
	}
	if err != nil {
		return ctx.NoContent(http.StatusServiceUnavailable)
	}
	use, ok := selectOneTime(grant, secret)
	if !ok {
		return ctx.NoContent(http.StatusNotFound)
	}
	value, status := use.consume(c, ctx, secret)
	if status == http.StatusConflict {
		status = http.StatusNotFound
	}
	if status != http.StatusOK {
		return ctx.NoContent(status)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]string{"value": string(value)})
}

// ConsumeNext returns the oldest unconsumed value for the session. Callers do
// not need to know the server-generated secret ID.
func (c *SessionSecretController) ConsumeNext(ctx echo.Context) error {
	grant, ok := issueRuntime[consumeNextSecret](c, ctx)
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	return c.consumeNextWithGrant(ctx, grant)
}

func (c *SessionSecretController) consumeNextWithGrant(ctx echo.Context, grant secretGrant[consumeNextSecret]) error {
	if !grant.matches(ctx) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	sessionID := grant.target.Session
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
			use, ok := selectOneTime(grant, secret)
			if !ok {
				continue
			}
			value, status := use.consume(c, ctx, secret)
			if status == http.StatusConflict {
				conflicted = true
				break
			}
			if status == http.StatusNotFound || status == http.StatusGone {
				continue
			}
			if status != http.StatusOK {
				return ctx.NoContent(status)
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

type oneTimeConsumeOp interface {
	consumeSecret | consumeNextSecret
}

// Selection turns the runtime's session-level grant into a grant for exactly
// one authorization of one object. No value leaves storage before a winning CAS.
type oneTimeUse[Op oneTimeConsumeOp] struct {
	grant                         secretGrant[Op]
	name, uid, revision, deadline string
}

func selectOneTime[Op oneTimeConsumeOp](grant secretGrant[Op], s *corev1.Secret) (oneTimeUse[Op], bool) {
	if !grant.owns(s) || s.Annotations[oneTimeSecretConsumedAt] != "" {
		return oneTimeUse[Op]{}, false
	}
	return oneTimeUse[Op]{grant: grant, name: s.Name, uid: string(s.UID), revision: s.ResourceVersion, deadline: s.Annotations[oneTimeSecretExpiresAt]}, true
}

func (u oneTimeUse[Op]) consume(c *SessionSecretController, ctx echo.Context, s *corev1.Secret) ([]byte, int) {
	if !runtimeCurrent(c, ctx, u.grant) {
		return nil, http.StatusUnauthorized
	}
	if !u.grant.owns(s) || s.Name != u.name || string(s.UID) != u.uid || s.ResourceVersion != u.revision || s.Annotations[oneTimeSecretExpiresAt] != u.deadline || s.Annotations[oneTimeSecretConsumedAt] != "" {
		return nil, http.StatusNotFound
	}
	expires, err := time.Parse(time.RFC3339Nano, u.deadline)
	now := c.now().UTC()
	expired := err != nil || !now.Before(expires)
	if _, ok := s.Data[oneTimeSecretValueKey]; !ok && !expired {
		return nil, http.StatusNotFound
	}
	consumed := now.Format(time.RFC3339Nano)
	s.Annotations[oneTimeSecretConsumedAt] = consumed
	saved, err := c.client.CoreV1().Secrets(c.namespace).Update(ctx.Request().Context(), s, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return nil, http.StatusConflict
	}
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if !runtimeCurrent(c, ctx, u.grant) {
		return nil, http.StatusUnauthorized
	}
	if expired || !c.now().Before(expires) {
		return nil, http.StatusGone
	}
	if saved == nil || saved.Name != u.name || string(saved.UID) != u.uid || !u.grant.owns(saved) || saved.Annotations[oneTimeSecretConsumedAt] != consumed || saved.Annotations[oneTimeSecretExpiresAt] != u.deadline {
		return nil, http.StatusConflict
	}
	value, ok := saved.Data[oneTimeSecretValueKey]
	if !ok {
		return nil, http.StatusNotFound
	}
	return value, http.StatusOK
}

func oneTimeSecretName(sessionID, id string) string {
	digest := sha256.Sum256([]byte(sessionID + "\x00" + id))
	return oneTimeSecretPrefix + hex.EncodeToString(digest[:])
}

func oneTimeSecretSessionLabel(sessionID string) string {
	digest := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(digest[:16])
}

func (c *SessionSecretController) WithRunnerStore(runners runnercore.Store) *SessionSecretController {
	c.runners = runners
	return c
}
