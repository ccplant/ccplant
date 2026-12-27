package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/runtimeconfig"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	proxyconfig "github.com/takutakahashi/agentapi-proxy/pkg/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	adminSettingsHeadKey       = "agentapi-admin-system-settings-head"
	adminSettingsVersionPrefix = "agentapi-admin-system-settings-v"
	adminSettingsTypeLabel     = "agentapi.proxy/type"
	adminSettingsVersionType   = "admin-system-settings-version"
	adminSettingsDataKey       = "settings.json"
	adminSettingsHeadDataKey   = "head.json"
	maxAdminSettingsSize       = 1024 * 1024
)

// AdminSettingsController stores one complete settings.json snapshot per
// revision. Snapshots are immutable; a small CAS-updated head record points at
// the current revision.
type AdminSettingsController struct {
	store     kvstore.Store
	namespace string
	defaults  map[string]interface{}
	provider  *runtimeconfig.Provider
}

func (c *AdminSettingsController) WithRuntimeConfigProvider(provider *runtimeconfig.Provider) *AdminSettingsController {
	c.provider = provider
	return c
}

func canLoadSettingsHead(op entities.Permission, base int64) bool {
	return op == entities.PermissionSystemSettingsRead && base == 0 || op == entities.PermissionSystemSettingsUpdate
}

func (c *AdminSettingsController) runtimeDefaults(ctx context.Context, g auth.SystemSettingsGrant, op entities.Permission, version int64) map[string]interface{} {
	if !canLoadSettingsHead(op, version) || !g.Matches(ctx, op, c.target(version)) {
		return nil
	}
	if c.provider != nil {
		return adminSettingsDefaults(c.provider.Current())
	}
	return c.defaults
}

func NewAdminSettingsController(store kvstore.Store, namespace string, cfg ...*proxyconfig.Config) *AdminSettingsController {
	controller := &AdminSettingsController{store: store, namespace: namespace, defaults: map[string]interface{}{}}
	if len(cfg) > 0 && cfg[0] != nil {
		controller.defaults = adminSettingsDefaults(cfg[0])
	}
	return controller
}

type adminSettingsDocument struct {
	SchemaVersion int                    `json:"schema_version"`
	Version       int64                  `json:"version"`
	Sections      map[string]interface{} `json:"sections"`
	UpdatedAt     time.Time              `json:"updated_at"`
}

type adminSettingsUpdate struct {
	BaseVersion int64                  `json:"base_version"`
	Sections    map[string]interface{} `json:"sections"`
}

type adminSettingsHead struct {
	CurrentVersion int64     `json:"current_version"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type adminSettingsResponse struct {
	SchemaVersion    int                    `json:"schema_version"`
	Version          int64                  `json:"version"`
	Sections         map[string]interface{} `json:"sections"`
	SecretConfigured map[string]bool        `json:"secret_configured"`
	UpdatedAt        time.Time              `json:"updated_at,omitempty"`
	// RuntimeApplied is always false today: runtime application of admin
	// settings is disabled (see runtimeconfig.Provider), so saved settings
	// only persist for audit until the next deployment re-reads base config.
	RuntimeApplied bool `json:"runtime_applied"`
}

type adminSettingsVersion struct {
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

var adminSecretPaths = []string{
	"github.oauth.client_secret", "github.app.private_key",
	"slack.bot_token", "slack.app_token", "slack.signing_secret",
	"notifications.vapid_private_key", "security.encryption_key",
	"storage.database_url", "storage.database_auth_token", "storage.redis_password",
	"integrations.google_client_secret", "integrations.todoist_client_secret",
}

func (c *AdminSettingsController) target(version int64) auth.SystemSettingsTarget {
	return auth.SystemSettingsTarget{Scope: authzscope.SystemScope(), Namespace: c.namespace, Version: version}
}

func (c *AdminSettingsController) Get(ctx echo.Context) error {
	var version int64
	var err error
	if requested := ctx.QueryParam("version"); requested != "" {
		version, err = strconv.ParseInt(requested, 10, 64)
		if err != nil || version < 1 {
			return echo.ErrBadRequest
		}
	}
	request := ctx.Request().Context()
	g, ok := auth.AuthorizeSystemSettings(request, entities.PermissionSystemSettingsRead, c.target(version))
	if !ok {
		return echo.ErrForbidden
	}
	ctx.Response().Header().Set("Cache-Control", "private, no-store")
	var doc adminSettingsDocument
	if version > 0 {
		doc, _, err = c.loadVersion(request, g, version)
	} else {
		doc, _, err = c.loadCurrent(request, g, entities.PermissionSystemSettingsRead, 0)
	}
	if errors.Is(err, kvstore.ErrNotFound) {
		if version != 0 {
			return echo.ErrNotFound
		}
		doc = adminSettingsDocument{SchemaVersion: 1, Sections: cloneSections(c.runtimeDefaults(request, g, entities.PermissionSystemSettingsRead, 0))}
		return ctx.JSON(http.StatusOK, sanitizeAdminSettings(doc, c.runtimeApplied()))
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load admin settings").SetInternal(err)
	}
	if ctx.QueryParam("version") == "" {
		mergeMissing(doc.Sections, c.runtimeDefaults(request, g, entities.PermissionSystemSettingsRead, 0))
	}
	return ctx.JSON(http.StatusOK, sanitizeAdminSettings(doc, c.runtimeApplied()))
}

func (c *AdminSettingsController) ListVersions(ctx echo.Context) error {
	request := ctx.Request().Context()
	g, ok := auth.AuthorizeSystemSettings(request, entities.PermissionSystemSettingsList, c.target(0))
	if !ok {
		return echo.ErrForbidden
	}
	versions, err := c.listVersions(request, g)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list admin settings versions").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"versions": versions})
}

func (c *AdminSettingsController) listVersions(ctx context.Context, g auth.SystemSettingsGrant) ([]adminSettingsVersion, error) {
	if !g.Matches(ctx, entities.PermissionSystemSettingsList, c.target(0)) {
		return nil, kvstore.ErrAccessDenied
	}
	records, err := c.store.List(ctx, kvstore.Query{
		Kind:          kvstore.KindSecret,
		Namespace:     c.namespace,
		KeyPrefix:     adminSettingsVersionPrefix,
		LabelSelector: adminSettingsTypeLabel + "=" + adminSettingsVersionType,
	})
	if err != nil {
		return nil, err
	}
	versions := make([]adminSettingsVersion, 0)
	for _, record := range records {
		if record.Namespace != c.namespace || !strings.HasPrefix(record.Key, adminSettingsVersionPrefix) {
			continue
		}
		doc, err := decodeDocument(record)
		if err == nil {
			versions = append(versions, adminSettingsVersion{Version: doc.Version, UpdatedAt: doc.UpdatedAt})
		}
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
	return versions, nil
}

func (c *AdminSettingsController) Put(ctx echo.Context) error {
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxAdminSettingsSize)
	var requested adminSettingsUpdate
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&requested); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid admin settings document").SetInternal(err)
	}
	if requested.Sections == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "sections is required")
	}

	request := ctx.Request().Context()
	g, ok := auth.AuthorizeSystemSettings(request, entities.PermissionSystemSettingsUpdate, c.target(requested.BaseVersion))
	if !ok {
		return echo.ErrForbidden
	}
	current, headRecord, err := c.loadCurrent(request, g, entities.PermissionSystemSettingsUpdate, requested.BaseVersion)
	if errors.Is(err, kvstore.ErrConflict) {
		return echo.ErrConflict
	}
	if errors.Is(err, kvstore.ErrNotFound) {
		if requested.BaseVersion != 0 {
			return echo.NewHTTPError(http.StatusConflict, "admin settings version is stale")
		}
		current = adminSettingsDocument{Sections: cloneSections(c.runtimeDefaults(request, g, entities.PermissionSystemSettingsUpdate, requested.BaseVersion))}
	} else if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load admin settings").SetInternal(err)
	} else if requested.BaseVersion != current.Version {
		return echo.NewHTTPError(http.StatusConflict, "admin settings version is stale")
	}
	mergeMissing(current.Sections, c.runtimeDefaults(request, g, entities.PermissionSystemSettingsUpdate, requested.BaseVersion))

	preserveOmittedSecrets(current.Sections, requested.Sections)
	now := time.Now().UTC()
	doc := adminSettingsDocument{SchemaVersion: 1, Version: current.Version + 1, Sections: requested.Sections, UpdatedAt: now}
	err = c.commit(request, g, doc, headRecord)
	if errors.Is(err, kvstore.ErrConflict) {
		return echo.ErrConflict
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save settings").SetInternal(err)
	}
	if c.provider != nil {
		if err := c.provider.Apply(doc.Version, doc.Sections); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "settings were saved but could not be applied").SetInternal(err)
		}
	}
	return ctx.JSON(http.StatusOK, sanitizeAdminSettings(doc, c.runtimeApplied()))
}

func (c *AdminSettingsController) commit(ctx context.Context, g auth.SystemSettingsGrant, doc adminSettingsDocument, head kvstore.Record) error {
	allowed := func() bool {
		return doc.Version > 0 && g.Matches(ctx, entities.PermissionSystemSettingsUpdate, c.target(doc.Version-1))
	}
	if !allowed() {
		return kvstore.ErrAccessDenied
	}
	snapshot, err := c.record(versionKey(doc.Version), adminSettingsVersionType, adminSettingsDataKey, doc)
	if err != nil {
		return err
	}
	next, err := c.record(adminSettingsHeadKey, "admin-system-settings-head", adminSettingsHeadDataKey, adminSettingsHead{CurrentVersion: doc.Version, UpdatedAt: doc.UpdatedAt})
	if err != nil {
		return err
	}
	action := kvstore.MutationCreate
	if doc.Version > 1 {
		var old adminSettingsHead
		if head.Namespace != c.namespace || head.Key != adminSettingsHeadKey || decodeSecretData(head, adminSettingsHeadDataKey, &old) != nil || old.CurrentVersion != doc.Version-1 {
			return kvstore.ErrConflict
		}
		next.Version = head.Version
		action = kvstore.MutationUpdate
	}
	if !allowed() {
		return kvstore.ErrAccessDenied
	}
	if tx, ok := c.store.(kvstore.AtomicMutator); ok {
		if action == kvstore.MutationUpdate && next.Version <= 0 {
			return kvstore.ErrConflict
		}
		_, err = tx.ApplyAtomically(ctx, []kvstore.Mutation{{Type: kvstore.MutationCreate, Record: snapshot}, {Type: action, Record: next}})
		return err
	}
	// Kubernetes has no multi-record transaction. The immutable key serializes writers.
	if _, err = c.store.Create(ctx, snapshot); err != nil {
		return err
	}
	if !allowed() {
		return kvstore.ErrAccessDenied
	}
	if action == kvstore.MutationCreate {
		_, err = c.store.Create(ctx, next)
	} else {
		_, err = c.store.Update(ctx, next)
	}
	return err
}

func (c *AdminSettingsController) record(name, kind, key string, value any) (kvstore.Record, error) {
	raw, err := marshalSecret(name, kind, key, value)
	return kvstore.Record{Kind: kvstore.KindSecret, Namespace: c.namespace, Key: name, Labels: map[string]string{adminSettingsTypeLabel: kind, "agentapi.proxy/scope": authzscope.ScopeSystem}, Value: raw}, err
}

func adminSettingsDefaults(cfg *proxyconfig.Config) map[string]interface{} {
	sections := map[string]interface{}{}
	put := func(path string, value interface{}) { setNestedValue(sections, path, value) }

	if cfg.Auth.GitHub != nil {
		put("github.oauth.enabled", cfg.Auth.GitHub.Enabled)
		put("github.enterprise.base_url", cfg.Auth.GitHub.BaseURL)
		put("authentication.allow_users_without_team", cfg.Auth.GitHub.UserMapping.AllowUsersWithoutTeam)
		put("authentication.default_role", cfg.Auth.GitHub.UserMapping.DefaultRole)
		put("authentication.default_permissions", strings.Join(cfg.Auth.GitHub.UserMapping.DefaultPermissions, "\n"))
		put("authentication.team_role_mapping", cfg.Auth.GitHub.UserMapping.TeamRoleMapping)
		if cfg.Auth.GitHub.OAuth != nil {
			put("github.oauth.client_id", cfg.Auth.GitHub.OAuth.ClientID)
			put("github.oauth.client_secret", cfg.Auth.GitHub.OAuth.ClientSecret)
			put("github.oauth.scope", cfg.Auth.GitHub.OAuth.Scope)
		}
	}
	put("slack.session_ttl", cfg.SessionTTLWorker.SlackbotSessionTTL)
	put("notifications.webhook_base_url", cfg.Webhook.BaseURL)
	put("notifications.github_enterprise_host", cfg.Webhook.GitHubEnterpriseHost)
	put("workers.schedule.enabled", cfg.ScheduleWorker.Enabled)
	put("workers.schedule.check_interval", cfg.ScheduleWorker.CheckInterval)
	put("workers.stock.enabled", cfg.StockInventoryWorker.Enabled)
	put("workers.stock.check_interval", cfg.StockInventoryWorker.CheckInterval)
	put("workers.stock.target_count", cfg.StockInventoryWorker.TargetCount)
	put("workers.stock.docker_enabled", cfg.StockInventoryWorker.DockerEnabled)
	put("sessions.image", cfg.KubernetesSession.Image)
	put("sessions.cpu_request", cfg.KubernetesSession.CPURequest)
	put("sessions.cpu_limit", cfg.KubernetesSession.CPULimit)
	put("sessions.memory_request", cfg.KubernetesSession.MemoryRequest)
	put("sessions.memory_limit", cfg.KubernetesSession.MemoryLimit)
	put("sessions.executor_enabled", cfg.KubernetesSession.ExecutorEnabled)
	put("sessions.executor_cpu_request", cfg.KubernetesSession.ExecutorCPURequest)
	put("sessions.executor_cpu_limit", cfg.KubernetesSession.ExecutorCPULimit)
	put("sessions.executor_memory_request", cfg.KubernetesSession.ExecutorMemoryRequest)
	put("sessions.executor_memory_limit", cfg.KubernetesSession.ExecutorMemoryLimit)
	if cfg.KubernetesSession.PVCEnabled != nil {
		put("sessions.pvc_enabled", *cfg.KubernetesSession.PVCEnabled)
	}
	put("sessions.pvc_storage_class", cfg.KubernetesSession.PVCStorageClass)
	put("sessions.pvc_size", cfg.KubernetesSession.PVCStorageSize)
	put("sessions.pod_start_timeout", cfg.KubernetesSession.PodStartTimeout)
	put("sessions.pod_stop_timeout", cfg.KubernetesSession.PodStopTimeout)
	put("sessions.otel_enabled", cfg.KubernetesSession.OtelCollectorEnabled)
	put("security.network_filter_image", cfg.KubernetesSession.NetworkFilterImage)
	put("storage.backend", cfg.KVStore.Backend)
	put("storage.database_url", cfg.KVStore.DatabaseURL)
	put("storage.database_auth_token", cfg.KVStore.AuthToken)
	put("storage.usage_enabled", cfg.Usage.Enabled)
	put("storage.redis_enabled", cfg.Redis.Addr != "")
	put("storage.redis_address", cfg.Redis.Addr)
	put("storage.redis_password", cfg.Redis.Password)
	put("storage.redis_tls_enabled", cfg.Redis.TLSEnabled)
	put("integrations.scia_enabled", cfg.Scia.Enabled)
	put("integrations.todoist_enabled", cfg.Scia.TodoistCredential != "")

	for path, envName := range map[string]string{
		"notifications.base_url": "NOTIFICATION_BASE_URL", "notifications.vapid_public_key": "VAPID_PUBLIC_KEY",
		"notifications.vapid_private_key": "VAPID_PRIVATE_KEY", "notifications.vapid_contact_email": "VAPID_CONTACT_EMAIL",
		"sessions.claude_args": "CLAUDE_ARGS", "github.oauth.allowed_redirect_uris": "OAUTH_ALLOWED_REDIRECT_URIS",
		"github.app.id": "GITHUB_APP_ID", "github.app.installation_id": "GITHUB_INSTALLATION_ID",
		"github.app.private_key": "GITHUB_APP_PEM", "slack.bot_token": "SLACK_BOT_TOKEN",
		"slack.app_token": "SLACK_APP_TOKEN", "slack.signing_secret": "SLACK_SIGNING_SECRET",
	} {
		if value, ok := os.LookupEnv(envName); ok {
			put(path, value)
		}
	}
	return sections
}

func cloneSections(source map[string]interface{}) map[string]interface{} {
	data, _ := json.Marshal(source)
	cloned := map[string]interface{}{}
	_ = json.Unmarshal(data, &cloned)
	return cloned
}

func mergeMissing(target, defaults map[string]interface{}) {
	for key, value := range defaults {
		defaultMap, nested := value.(map[string]interface{})
		if nested {
			targetMap, ok := target[key].(map[string]interface{})
			if !ok {
				targetMap = map[string]interface{}{}
				target[key] = targetMap
			}
			mergeMissing(targetMap, defaultMap)
		} else if _, exists := target[key]; !exists {
			target[key] = value
		}
	}
}

func setNestedValue(root map[string]interface{}, path string, value interface{}) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]interface{})
		if !ok {
			next = map[string]interface{}{}
			current[part] = next
		}
		current = next
	}
	current[parts[len(parts)-1]] = value
}

func (c *AdminSettingsController) loadCurrent(ctx context.Context, g auth.SystemSettingsGrant, op entities.Permission, base int64) (adminSettingsDocument, kvstore.Record, error) {
	if !canLoadSettingsHead(op, base) || !g.Matches(ctx, op, c.target(base)) {
		return adminSettingsDocument{}, kvstore.Record{}, kvstore.ErrAccessDenied
	}
	headRecord, err := c.store.Get(ctx, kvstore.KindSecret, c.namespace, adminSettingsHeadKey)
	if err != nil {
		return adminSettingsDocument{}, kvstore.Record{}, err
	}
	var head adminSettingsHead
	if err := decodeSecretData(headRecord, adminSettingsHeadDataKey, &head); err != nil {
		return adminSettingsDocument{}, headRecord, err
	}
	if headRecord.Namespace != c.namespace || headRecord.Key != adminSettingsHeadKey || head.CurrentVersion < 1 {
		return adminSettingsDocument{}, headRecord, kvstore.ErrAccessDenied
	}
	if op == entities.PermissionSystemSettingsUpdate && head.CurrentVersion != base {
		return adminSettingsDocument{}, headRecord, kvstore.ErrConflict
	}
	if !g.Matches(ctx, op, c.target(base)) {
		return adminSettingsDocument{}, headRecord, kvstore.ErrAccessDenied
	}
	record, err := c.store.Get(ctx, kvstore.KindSecret, c.namespace, versionKey(head.CurrentVersion))
	if err != nil {
		return adminSettingsDocument{}, headRecord, fmt.Errorf("inconsistent settings head: %v", err)
	}
	if record.Namespace != c.namespace || record.Key != versionKey(head.CurrentVersion) {
		return adminSettingsDocument{}, headRecord, kvstore.ErrAccessDenied
	}
	doc, err := decodeDocument(record)
	return doc, headRecord, err
}

func (c *AdminSettingsController) loadVersion(ctx context.Context, g auth.SystemSettingsGrant, version int64) (adminSettingsDocument, kvstore.Record, error) {
	if version < 1 || !g.Matches(ctx, entities.PermissionSystemSettingsRead, c.target(version)) {
		return adminSettingsDocument{}, kvstore.Record{}, kvstore.ErrAccessDenied
	}
	record, err := c.store.Get(ctx, kvstore.KindSecret, c.namespace, versionKey(version))
	if err != nil {
		return adminSettingsDocument{}, kvstore.Record{}, err
	}
	if record.Namespace != c.namespace || record.Key != versionKey(version) {
		return adminSettingsDocument{}, record, kvstore.ErrAccessDenied
	}
	doc, err := decodeDocument(record)
	return doc, record, err
}

func decodeDocument(record kvstore.Record) (adminSettingsDocument, error) {
	var doc adminSettingsDocument
	if err := decodeSecretData(record, adminSettingsDataKey, &doc); err != nil {
		return doc, err
	}
	if doc.Version < 1 || record.Key != versionKey(doc.Version) {
		return doc, kvstore.ErrAccessDenied
	}
	if doc.Sections == nil {
		doc.Sections = map[string]interface{}{}
	}
	return doc, nil
}

func decodeSecretData(record kvstore.Record, key string, target interface{}) error {
	var secret corev1.Secret
	if err := json.Unmarshal(record.Value, &secret); err != nil {
		return fmt.Errorf("decode KV secret: %w", err)
	}
	kind := adminSettingsVersionType
	if key == adminSettingsHeadDataKey {
		kind = "admin-system-settings-head"
	}
	if record.Kind != kvstore.KindSecret || secret.Name != record.Key || secret.Namespace != "" && secret.Namespace != record.Namespace || secret.Labels[adminSettingsTypeLabel] != kind {
		return kvstore.ErrAccessDenied
	}
	// Legacy System ownership requires a reserved key and matching typed envelope.
	for _, labels := range []map[string]string{record.Labels, secret.Labels, secret.Annotations} {
		if scope, exists := labels["agentapi.proxy/scope"]; exists && scope != authzscope.ScopeSystem {
			return kvstore.ErrAccessDenied
		}
		if labels["agentapi.proxy/type"] != "" && labels["agentapi.proxy/type"] != kind {
			return kvstore.ErrAccessDenied
		}
		for _, k := range []string{"user-id", "team-id", "owner-id", "owner-hash", "team-hash"} {
			if labels["agentapi.proxy/"+k] != "" {
				return kvstore.ErrAccessDenied
			}
		}
	}
	if err := json.Unmarshal(secret.Data[key], target); err != nil {
		return fmt.Errorf("decode KV document: %w", err)
	}
	return nil
}

func marshalSecret(name, recordType, dataKey string, value interface{}) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	secret := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{adminSettingsTypeLabel: recordType, "agentapi.proxy/scope": authzscope.ScopeSystem}}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{dataKey: data}}
	return json.Marshal(secret)
}

func versionKey(version int64) string {
	return fmt.Sprintf("%s%010d", adminSettingsVersionPrefix, version)
}

func sanitizeAdminSettings(doc adminSettingsDocument, runtimeApplied bool) adminSettingsResponse {
	copyBytes, _ := json.Marshal(doc.Sections)
	sections := map[string]interface{}{}
	_ = json.Unmarshal(copyBytes, &sections)
	configured := map[string]bool{}
	for _, path := range adminSecretPaths {
		if value, ok := getNestedString(sections, path); ok && value != "" {
			configured[path] = true
			deleteNested(sections, path)
		}
	}
	return adminSettingsResponse{SchemaVersion: doc.SchemaVersion, Version: doc.Version, Sections: sections, SecretConfigured: configured, UpdatedAt: doc.UpdatedAt, RuntimeApplied: runtimeApplied}
}

// runtimeApplied reports whether saved settings take effect in the running
// process. The runtime config provider does not apply admin-managed settings
// today (secret-wiping defect, see runtimeconfig.Provider), so this is false
// and the admin UI must surface it (ccplant-deploy#66 F4).
func (c *AdminSettingsController) runtimeApplied() bool {
	if c.provider == nil {
		return false
	}
	return c.provider.RuntimeApplicationEnabled()
}

func preserveOmittedSecrets(existing, requested map[string]interface{}) {
	for _, path := range adminSecretPaths {
		if _, present := getNestedString(requested, path); present {
			continue
		}
		if value, ok := getNestedString(existing, path); ok {
			setNested(requested, path, value)
		}
	}
}

func getNestedString(root map[string]interface{}, path string) (string, bool) {
	parts := strings.Split(path, ".")
	var current interface{} = root
	for _, part := range parts {
		object, ok := current.(map[string]interface{})
		if !ok {
			return "", false
		}
		current, ok = object[part]
		if !ok {
			return "", false
		}
	}
	value, ok := current.(string)
	return value, ok
}

func setNested(root map[string]interface{}, path, value string) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]interface{})
		if !ok {
			next = map[string]interface{}{}
			current[part] = next
		}
		current = next
	}
	current[parts[len(parts)-1]] = value
}

func deleteNested(root map[string]interface{}, path string) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]interface{})
		if !ok {
			return
		}
		current = next
	}
	delete(current, parts[len(parts)-1])
}
