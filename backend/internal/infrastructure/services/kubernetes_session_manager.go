package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	coreallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	coresessioncontrol "github.com/takutakahashi/agentapi-proxy/internal/core/sessioncontrol"
	coreRunner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	infrasessionallocation "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	personalapikey "github.com/takutakahashi/agentapi-proxy/internal/usecases/personal_api_key"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/proxybinary"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/settingspatch"
	"github.com/takutakahashi/agentapi-proxy/pkg/startup"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/sync/singleflight"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/yaml"
)

// provisionerPort is the TCP port on which agent-provisioner listens inside session Pods.
// It serves local health/status and sandbox-domain endpoints; provisioning work
// is pulled from the proxy internal API by the session Pod.
const provisionerPort = 9001

const (
	agentSocketPath       = "/tmp/ccplant/agent.sock"
	provisionerSocketPath = "/tmp/ccplant/provisioner.sock"
	nfaLogPath            = "/run/nfa/network-filter.log"
)

const stockPodTemplateHashLabel = "agentapi.proxy/pod-template-hash"

const runnerParentRequestTimeout = 10 * time.Second

var instrumentedHTTPClient = &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}

const sessionControlConnectionTimeout = time.Second

const (
	sessionSuspendAtAnnotation               = "agentapi.proxy/suspend-at"
	sessionSuspendedAtAnnotation             = "agentapi.proxy/suspended-at"
	sessionAutoSuspendEnabledAnnotation      = "agentapi.proxy/auto-suspend-enabled"
	sessionAutoSuspendIdleSecondsAnnotation  = "agentapi.proxy/auto-suspend-idle-seconds"
	sessionAutoSuspendPolicySourceAnnotation = "agentapi.proxy/auto-suspend-policy-source"
	sessionSuspendOwnerAnnotation            = "agentapi.proxy/suspend-owner"
	sessionSuspendOwnerExpiresAtAnnotation   = "agentapi.proxy/suspend-owner-expires-at"
)

// Ownership must outlive the longest queued checkpoint command (30 minutes)
// so another replica cannot start a duplicate while the first is still waiting.
const sessionSuspendOwnershipTTL = 35 * time.Minute

const podRuntimeStatusUnknownGrace = 2 * time.Minute

const suspendedWorkloadDeletionTimeout = 30 * time.Second

var ErrInvalidRunnerToken = stderrors.New("invalid runner token")

// ProvisionerPort is the exported version of provisionerPort for use by other packages
// (e.g. the session controller error handler that checks provisioner /status).
const ProvisionerPort = provisionerPort

func localHTTPProbe(path string, port int) corev1.ProbeHandler {
	return corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
		"curl", "--fail", "--silent", "--show-error", "--max-time", "1",
		fmt.Sprintf("http://127.0.0.1:%d%s", port, path),
	}}}
}

func localUnixHTTPProbe(path, socketPath string) corev1.ProbeHandler {
	return corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
		"curl", "--fail", "--silent", "--show-error", "--max-time", "1",
		"--unix-socket", socketPath, "http://localhost" + path,
	}}}
}

// nfaProxyPort is the default forward proxy port exposed by takutakahashi/nfa.
const nfaProxyPort = 3128

// KubernetesSessionManager manages sessions using Kubernetes Deployments
// ServiceAccountEnsurer ensures a service account exists for a team.
// Implementations must be safe to call concurrently.
type ServiceAccountEnsurer interface {
	EnsureServiceAccount(ctx context.Context, teamID string) error
}

// PersonalAPIKeyLoader registers a newly-created personal API key in the
// authentication layer so it can be used immediately without a proxy restart.
// Implementations must be safe to call concurrently.
type PersonalAPIKeyLoader interface {
	LoadPersonalAPIKey(ctx context.Context, apiKey *entities.PersonalAPIKey) error
}

// SessionStatusEvent represents a proxy-level status change event for any session.
// It is emitted by KubernetesSessionManager whenever a session's status changes,
// and is delivered to all active SSE/long-poll subscribers.
type SessionStatusEvent = portrepos.SessionStatusEvent

// SessionMessageEvent represents a message_update event for a specific session.
// It is emitted by KubernetesSessionManager whenever the agentapi backend for a session
// sends a message_update SSE event, and is delivered to per-session long-poll subscribers.
type SessionMessageEvent = portrepos.SessionMessageEvent

// SessionDeletedHandler is a callback invoked just before a session's Kubernetes resources
// are removed. At this point the session's Service endpoint is still reachable, so handlers
// can safely call GetMessages or other in-session APIs.
// Handlers are called synchronously and their errors are intentionally ignored so that
// session deletion always proceeds regardless of handler failures.
type SessionDeletedHandler func(ctx context.Context, session entities.Session)

type KubernetesSessionManager struct {
	restartHTTPClient   *http.Client
	podStatusHTTPClient *http.Client
	sessionProfileRepo  portrepos.SessionProfileRepository
	config              *config.Config
	k8sConfig           *config.KubernetesSessionConfig
	configProvider      interface {
		Current() *config.Config
		AgentDefaults() settingspatch.SettingsPatch
	}
	client             kubernetes.Interface
	verbose            bool
	logger             *logger.Logger
	sessions           map[string]*KubernetesSession
	mutex              sync.RWMutex
	authNotificationMu sync.Mutex
	authNotifiedAt     map[string]time.Time
	authNotifier       func(userID, title, body, notificationType string, data map[string]interface{}) error
	namespace          string
	settingsRepo       portrepos.SettingsRepository
	teamConfigRepo     portrepos.TeamConfigRepository
	personalAPIKeyRepo portrepos.PersonalAPIKeyRepository
	sandboxPolicyRepo  portrepos.SandboxPolicyRepository
	userFileRepo       portrepos.UserFileRepository

	settingsSecretClient    kubernetes.Interface
	settingsSecretNamespace string

	slackTokenClient    kubernetes.Interface
	slackTokenNamespace string

	// credentialsRepo reads managed credential files (e.g. ~/.codex/auth.json,
	// ~/.claude/.credentials.json) from the application KV store, which is the
	// canonical store written to by the credentials/Codex device-auth flows.
	credentialsRepo       portrepos.CredentialsRepository
	personalAPIKeyLoader  PersonalAPIKeyLoader
	serviceAccountEnsurer ServiceAccountEnsurer
	// onSessionDeletedHandlers holds callbacks registered via AddSessionDeletedHandler.
	// Protected by handlersMutex.
	onSessionDeletedHandlers []SessionDeletedHandler
	handlersMutex            sync.RWMutex

	// Proxy-wide status change pub/sub.
	// globalSubs maps subscriber ID → buffered channel of SessionStatusEvent.
	// Protected by globalSubsMu.
	globalSubsMu    sync.Mutex
	globalSubs      map[uint64]chan SessionStatusEvent
	nextGlobalSubID uint64

	// Per-session message update pub/sub.
	// messageSubs[sessionID][subscriberID] = buffered channel of SessionMessageEvent.
	// Protected by messageSubsMu.
	messageSubsMu    sync.Mutex
	messageSubs      map[string]map[uint64]chan SessionMessageEvent
	nextMessageSubID uint64

	// statusEventRepo is the cross-pod status synchronisation backend.
	// When Redis is configured this is a RedisStatusRepository; otherwise it is
	// a NoopStatusRepository that keeps the existing single-pod behaviour.
	statusEventRepo portrepos.StatusEventRepository
	// podID uniquely identifies this proxy instance for Pub/Sub deduplication.
	podID string
	// statusSubCtx / statusSubCancel control the lifetime of the Redis subscriber goroutine.
	statusSubCtx    context.Context
	statusSubCancel context.CancelFunc
	suspendCancel   context.CancelFunc

	// sessionListCacheRepo is retained for invalidating legacy Redis list keys
	// written by older replicas during a rolling upgrade. ListSessions itself
	// reads from the informer stores below.
	sessionListCacheRepo portrepos.SessionListCacheRepository
	sessionInformerOnce  sync.Once
	sessionInformerCtx   context.Context
	sessionInformerStop  context.CancelFunc
	serviceInformer      cache.SharedIndexInformer
	workloadInformer     cache.SharedIndexInformer
	allocationInformer   cache.SharedIndexInformer
	allocationListMu     sync.RWMutex
	allocationListCache  *corev1.SecretList
	allocationListUntil  time.Time
	allocationListLoad   singleflight.Group

	// sessionAllocatorEnabled routes CreateSession through the leader-elected
	// SessionAllocator when the server has started that worker.
	sessionAllocatorEnabled bool

	sessionAllocationNotifier coreallocation.Notifier
	sessionControlStore       coresessioncontrol.Store
	sessionRouteRepo          portrepos.SessionRouteRepository
	runnerParentURL           string
	runnerManagerID           string
	runnerManagerToken        string
	runnerDefaultPool         string
	inheritedRuntimeProfile   *sessionsettings.RuntimeProfile
}

// RuntimeTrafficRequiresOutbound prevents controllers from falling back to a
// Kubernetes Service address when no reverse-RPC connection is available.
func (*KubernetesSessionManager) RuntimeTrafficRequiresOutbound() bool { return true }

// SetCodexAuthNotifier configures user notification delivery for expired Codex
// credentials. Delivery is deduplicated per user for one hour.
func (m *KubernetesSessionManager) SetCodexAuthNotifier(notifier func(string, string, string, string, map[string]interface{}) error) {
	m.authNotificationMu.Lock()
	m.authNotifier = notifier
	m.authNotificationMu.Unlock()
}

func (m *KubernetesSessionManager) notifyCodexAuthRequired(session *KubernetesSession) {
	if session == nil || session.Scope() != entities.ScopeUser || session.UserID() == "" {
		return
	}
	m.authNotificationMu.Lock()
	last := m.authNotifiedAt[session.UserID()]
	if !last.IsZero() && time.Since(last) < time.Hour {
		m.authNotificationMu.Unlock()
		return
	}
	notifier := m.authNotifier
	if notifier == nil {
		m.authNotificationMu.Unlock()
		return
	}
	if m.authNotifiedAt == nil {
		m.authNotifiedAt = make(map[string]time.Time)
	}
	m.authNotifiedAt[session.UserID()] = time.Now()
	m.authNotificationMu.Unlock()
	data := map[string]interface{}{"session_id": session.ID(), "url": "/settings#codex-device-auth", "error_code": "codex_auth_required"}
	if err := notifier(session.UserID(), "Codex の再認証が必要です", "Codex の認証期限が切れています。再認証してください。", "error", data); err != nil {
		log.Printf("[K8S_SESSION] Failed to notify user about Codex authentication: %v", err)
	}
}

func (m *KubernetesSessionManager) ConfigureSessionRunnerPool(parentURL, managerID, managerToken, defaultPool string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.runnerParentURL = strings.TrimRight(parentURL, "/")
	m.runnerManagerID = managerID
	m.runnerManagerToken = managerToken
	m.runnerDefaultPool = defaultPool
}

func (m *KubernetesSessionManager) SetConfigProvider(provider interface {
	Current() *config.Config
	AgentDefaults() settingspatch.SettingsPatch
}) {
	m.configProvider = provider
	m.refreshConfig()
}

func (m *KubernetesSessionManager) refreshConfig() {
	if m.configProvider == nil {
		return
	}
	current := m.configProvider.Current()
	// The provisioner token is startup-only secret material. Runtime settings
	// snapshots may intentionally omit secrets, so never replace a token that
	// was loaded from the environment or Kubernetes Secret with an empty value.
	if current.KubernetesSession.ProvisionerToken == "" && m.k8sConfig != nil {
		current.KubernetesSession.ProvisionerToken = m.k8sConfig.ProvisionerToken
	}
	resolveLegacySessionRuntimeImages(current)
	m.config = current
	m.k8sConfig = &current.KubernetesSession
	if m.inheritedRuntimeProfile != nil {
		m.applyRuntimeProfileLocked(m.inheritedRuntimeProfile)
	}
}

// resolveLegacySessionRuntimeImages upgrades the old single-image defaults in
// memory. This lets a manager create new Pods with immutable agent assets and
// inject the ccplant CLI from its own release without allowing the CLI image
// repository or tag to drift from the manager image.
func resolveLegacySessionRuntimeImages(cfg *config.Config) {
	if cfg == nil {
		return
	}
	repository := strings.TrimSuffix(strings.TrimSpace(cfg.SessionManager.ImageRepository), ":")
	version := strings.TrimSpace(cfg.SessionManager.CurrentVersion)
	if repository == "" || version == "" {
		return
	}
	managerImage := repository + ":" + version
	if strings.TrimSpace(cfg.KubernetesSession.Image) == managerImage {
		cfg.KubernetesSession.Image = config.DefaultKubernetesSessionImage
	}
	cfg.KubernetesSession.CLIImage = managerImage
}

func (m *KubernetesSessionManager) SetSessionControlStore(store coresessioncontrol.Store) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.sessionControlStore = store
}

// SetSessionRouteRepository enables the outbound direct-runtime transport for
// sessions allocated by the built-in manager. The Session Pod connects back to
// the parent; the parent never dials the Pod's agent port.
func (m *KubernetesSessionManager) SetSessionRouteRepository(repo portrepos.SessionRouteRepository) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.sessionRouteRepo = repo
}

// NewKubernetesSessionManager creates a new KubernetesSessionManager
func NewKubernetesSessionManager(
	cfg *config.Config,
	verbose bool,
	lgr *logger.Logger,
) (*KubernetesSessionManager, error) {
	// Get config using controller-runtime (supports in-cluster and kubeconfig)
	restConfig, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get kubernetes config: %w", err)
	}

	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return NewKubernetesSessionManagerWithClient(cfg, verbose, lgr, client)
}

// NewKubernetesSessionManagerWithClient creates a new KubernetesSessionManager with a custom client
// This is useful for testing with a fake client
func NewKubernetesSessionManagerWithClient(
	cfg *config.Config,
	verbose bool,
	lgr *logger.Logger,
	client kubernetes.Interface,
) (*KubernetesSessionManager, error) {
	resolveLegacySessionRuntimeImages(cfg)
	k8sConfig := &cfg.KubernetesSession

	// Determine namespace
	namespace := resolveKubernetesNamespace(k8sConfig.Namespace)

	log.Printf("[K8S_SESSION] Initialized KubernetesSessionManager in namespace: %s", namespace)

	// Determine pod identity for Pub/Sub deduplication.
	podID, _ := os.Hostname()
	if podID == "" {
		podID = "unknown"
	}

	subCtx, subCancel := context.WithCancel(context.Background())
	informerCtx, informerCancel := context.WithCancel(context.Background())

	manager := &KubernetesSessionManager{
		config:                    cfg,
		k8sConfig:                 k8sConfig,
		client:                    client,
		verbose:                   verbose,
		logger:                    lgr,
		sessions:                  make(map[string]*KubernetesSession),
		namespace:                 namespace,
		globalSubs:                make(map[uint64]chan SessionStatusEvent),
		messageSubs:               make(map[string]map[uint64]chan SessionMessageEvent),
		podID:                     podID,
		statusSubCtx:              subCtx,
		statusSubCancel:           subCancel,
		sessionInformerCtx:        informerCtx,
		sessionInformerStop:       informerCancel,
		sessionAllocationNotifier: infrasessionallocation.NewLocalNotifier(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := manager.ensureProvisionerToken(ctx); err != nil {
		return nil, fmt.Errorf("failed to ensure provisioner token: %w", err)
	}

	// Ensure OpenTelemetry Collector ConfigMap exists
	if err := manager.ensureOtelcolConfigMap(ctx); err != nil {
		log.Printf("[K8S_SESSION] Warning: Failed to ensure otelcol ConfigMap: %v", err)
		// Don't fail initialization if ConfigMap creation fails
	}
	if cfg.SessionPersistence.Backend != "" {
		if cfg.SessionPersistence.SuspendAfter != "" && cfg.SessionPersistence.SuspendAfter != "0" {
			if _, err := time.ParseDuration(cfg.SessionPersistence.SuspendAfter); err != nil {
				return nil, fmt.Errorf("invalid session_persistence.suspend_after: %w", err)
			}
		}
		suspendCtx, suspendCancel := context.WithCancel(context.Background())
		manager.suspendCancel = suspendCancel
		go manager.runSessionSuspendReconciler(suspendCtx)
	}

	return manager, nil
}

// ScheduleSessionSuspend persists the deadline on the canonical Service. The
// annotation survives proxy restarts and is reconciled by every proxy replica.
func (m *KubernetesSessionManager) ScheduleSessionSuspend(ctx context.Context, sessionID string) error {
	session := m.GetSession(sessionID)
	if session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	ks, ok := session.(*KubernetesSession)
	if !ok {
		return fmt.Errorf("session suspend is only supported by the Kubernetes session manager")
	}
	svc, getErr := m.client.CoreV1().Services(m.namespace).Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	if getErr == nil && isStockService(svc) {
		return nil
	}
	after, enabled, err := m.resolveAutoSuspendPolicy(ctx, ks)
	if err != nil {
		return err
	}
	// The Service is the canonical cross-replica policy for allocation and resume
	// settings. A replica restored from Kubernetes may not have those settings in
	// memory, while another replica has already persisted them. Prefer that
	// durable policy so a stable event cannot replace it with the manager default.
	hasCachedPolicy := ks.Request() != nil && ks.Request().ProvisionSettings != nil && ks.Request().ProvisionSettings.Session.AutoSuspendEnabled != nil
	hasPersistedSessionPolicy := getErr == nil && svc.Annotations[sessionAutoSuspendPolicySourceAnnotation] == "resume"
	if getErr == nil && (hasCachedPolicy || hasPersistedSessionPolicy) {
		if rawEnabled, ok := svc.Annotations[sessionAutoSuspendEnabledAnnotation]; ok {
			if parsedEnabled, parseErr := strconv.ParseBool(rawEnabled); parseErr == nil {
				enabled = parsedEnabled
			}
		}
		if rawSeconds := svc.Annotations[sessionAutoSuspendIdleSecondsAnnotation]; enabled && rawSeconds != "" {
			if seconds, parseErr := strconv.ParseInt(rawSeconds, 10, 64); parseErr == nil && seconds > 0 {
				after = time.Duration(seconds) * time.Second
			}
		}
	}
	if !enabled {
		patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":null,"%s":"false","%s":null}}}`, sessionSuspendAtAnnotation, sessionAutoSuspendEnabledAnnotation, sessionAutoSuspendIdleSecondsAnnotation))
		if _, err := m.client.CoreV1().Services(m.namespace).Patch(ctx, ks.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return err
		}
		log.Printf("[K8S_SESSION] Auto suspend is disabled for session %s; no suspend deadline scheduled", sessionID)
		return nil
	}
	deadline := time.Now().Add(after).UTC().Format(time.RFC3339Nano)
	patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":%q,"%s":null,"%s":"true","%s":%q}}}`, sessionSuspendAtAnnotation, deadline, sessionSuspendedAtAnnotation, sessionAutoSuspendEnabledAnnotation, sessionAutoSuspendIdleSecondsAnnotation, strconv.FormatInt(int64(after/time.Second), 10)))
	if _, err := m.client.CoreV1().Services(m.namespace).Patch(ctx, ks.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("persist suspend deadline: %w", err)
	}
	log.Printf("[K8S_SESSION] Session %s scheduled to suspend at %s", sessionID, deadline)
	return nil
}

// ApplyRunnerAutoSuspendPolicy reconciles allocation-specific policy onto a
// pre-warmed runner. Stock workloads start with the manager default and only
// learn the owning user's policy after the parent assigns an allocation.
func (m *KubernetesSessionManager) ApplyRunnerAutoSuspendPolicy(ctx context.Context, sessionID string, enabled *bool, minutes int) error {
	if enabled == nil {
		return nil
	}
	session, ok := m.GetSessionWithContext(ctx, sessionID).(*KubernetesSession)
	if !ok || session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	service, err := m.client.CoreV1().Services(m.namespace).Get(ctx, session.ServiceName(), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get session service: %w", err)
	}
	if service.Annotations[sessionAutoSuspendPolicySourceAnnotation] == "resume" {
		return nil
	}
	desiredEnabled := strconv.FormatBool(*enabled)
	desiredSeconds := strconv.FormatInt(int64(time.Duration(minutes)*time.Minute/time.Second), 10)
	policyAlreadyScheduled := service.Annotations[sessionAutoSuspendEnabledAnnotation] == desiredEnabled &&
		(!*enabled || service.Annotations[sessionAutoSuspendIdleSecondsAnnotation] == desiredSeconds) &&
		(service.Annotations[sessionSuspendAtAnnotation] != "" || service.Annotations[sessionSuspendedAtAnnotation] != "")
	req := session.Request()
	if req == nil {
		req = &entities.RunServerRequest{}
		session.SetRequest(req)
	}
	if req.ProvisionSettings == nil {
		req.ProvisionSettings = &sessionsettings.SessionSettings{}
	}
	req.ProvisionSettings.Session.AutoSuspendEnabled = enabled
	req.ProvisionSettings.Session.AutoSuspendMinutes = minutes
	if policyAlreadyScheduled {
		return nil
	}
	if !*enabled {
		patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":null,"%s":null,"%s":"false","%s":null}}}`, sessionSuspendAtAnnotation, sessionSuspendedAtAnnotation, sessionAutoSuspendEnabledAnnotation, sessionAutoSuspendIdleSecondsAnnotation))
		_, err = m.client.CoreV1().Services(m.namespace).Patch(ctx, session.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{})
		return err
	}
	deadline := time.Now().Add(time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339Nano)
	patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":%q,"%s":null,"%s":%q,"%s":%q}}}`, sessionSuspendAtAnnotation, deadline, sessionSuspendedAtAnnotation, sessionAutoSuspendEnabledAnnotation, desiredEnabled, sessionAutoSuspendIdleSecondsAnnotation, desiredSeconds))
	_, err = m.client.CoreV1().Services(m.namespace).Patch(ctx, session.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// ApplyRunnerAllocationMetadata persists allocation-specific metadata onto a
// pre-warmed runner so every manager replica can reconstruct the claimed session.
func (m *KubernetesSessionManager) ApplyRunnerAllocationMetadata(ctx context.Context, sessionID string, meta sessionsettings.SessionMeta) error {
	session, ok := m.GetSessionWithContext(ctx, sessionID).(*KubernetesSession)
	if !ok || session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	if meta.AgentType != "" {
		req := session.Request()
		if req == nil {
			req = &entities.RunServerRequest{}
			session.SetRequest(req)
		}
		req.AgentType = meta.AgentType
		patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"agentapi.proxy/agent-type":%q}}}`, meta.AgentType))
		if _, err := m.client.CoreV1().Services(m.namespace).Patch(ctx, session.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("persist runner agent type: %w", err)
		}
	}
	return m.ApplyRunnerAutoSuspendPolicy(ctx, sessionID, meta.AutoSuspendEnabled, meta.AutoSuspendMinutes)
}

// RefreshRunnerSessionStatus reconciles a leader's in-memory runner status
// with the Service and the workload that may have been changed by another replica.
func (m *KubernetesSessionManager) RefreshRunnerSessionStatus(ctx context.Context, sessionID string) error {
	session, ok := m.GetSessionWithContext(ctx, sessionID).(*KubernetesSession)
	if !ok || session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, session.ServiceName(), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get runner service: %w", err)
	}
	// Provisioning status is persisted in a Secret, while the in-memory status
	// update is local to the manager replica that receives the provisioner's
	// callback. The heartbeat leader can therefore still have this runner as
	// starting after setup failed on another replica. Reconcile the terminal
	// status before reporting it to the parent API.
	if provisionReq, provisionErr := m.getProvisionRequest(ctx, sessionID); provisionErr == nil && provisionReq.Status == "error" {
		session.applyProvisionRequestStatus(provisionReq)
		return nil
	}
	status := session.Status()
	if svc.Annotations[sessionSuspendedAtAnnotation] != "" {
		if status == "stopped" || !statusWatcherTerminal(status) {
			session.SetStatus("suspended")
		}
		return nil
	}
	if status != "suspended" && status != "stopped" {
		return nil
	}
	pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/session-id=" + sessionID,
	})
	if err != nil {
		return fmt.Errorf("list runner pods: %w", err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp != nil || !isPodReady(pod) || !pod.CreationTimestamp.After(session.UpdatedAt()) {
			continue
		}
		session.SetStatus("starting")
		return nil
	}
	return nil
}

func (m *KubernetesSessionManager) resolveAutoSuspendPolicy(ctx context.Context, session *KubernetesSession) (time.Duration, bool, error) {
	if req := session.Request(); req != nil {
		if req.ProvisionSettings != nil && req.ProvisionSettings.Session.AutoSuspendEnabled != nil {
			return time.Duration(req.ProvisionSettings.Session.AutoSuspendMinutes) * time.Minute, *req.ProvisionSettings.Session.AutoSuspendEnabled, nil
		}
		if m.settingsRepo == nil {
			return m.defaultAutoSuspendPolicy()
		}
		settingsName := req.UserID
		if req.Scope == entities.ScopeTeam && req.TeamID != "" {
			settingsName = req.TeamID
		}
		settings, err := m.settingsRepo.FindByName(settingsaccess.Launch(ctx, settingsName), settingsName)
		if err == nil && settings.AutoSuspend() != nil {
			policy := settings.AutoSuspend()
			if !policy.Enabled {
				return 0, false, nil
			}
			return time.Duration(policy.IdleTimeoutMinutes) * time.Minute, true, nil
		}
	}
	if m.config.SessionPersistence.Backend == "" {
		return 0, false, nil
	}
	return m.defaultAutoSuspendPolicy()
}

func (m *KubernetesSessionManager) defaultAutoSuspendPolicy() (time.Duration, bool, error) {
	if m.config.SessionPersistence.SuspendAfter == "" || m.config.SessionPersistence.SuspendAfter == "0" {
		return 0, false, nil
	}
	after, err := time.ParseDuration(m.config.SessionPersistence.SuspendAfter)
	if err != nil {
		return 0, false, fmt.Errorf("invalid session suspend timer: %w", err)
	}
	if after <= 0 {
		return 0, false, fmt.Errorf("invalid session suspend timer: duration must be positive")
	}
	return after, true, nil
}

// SuspendSession checkpoints persistent ACP state under the manager's policy
// and only then removes the workload. Callers request suspension; checkpointing
// remains an execution-plane concern.
func (m *KubernetesSessionManager) SuspendSession(ctx context.Context, sessionID string) error {
	return m.suspendSession(ctx, sessionID, nil)
}

func (m *KubernetesSessionManager) SuspendSessionWithSettings(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings) error {
	return m.suspendSession(ctx, sessionID, settings)
}

var (
	errSessionSetupInProgress    = stderrors.New("session setup has not completed")
	errSessionSetupFailed        = stderrors.New("session setup failed")
	errSessionSuspendNoLongerDue = stderrors.New("session is no longer due for idle suspend")
	errSessionRestartInProgress  = stderrors.New("session restart is in progress")
)

func (m *KubernetesSessionManager) suspendSession(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings) error {
	return m.suspendSessionIf(ctx, sessionID, settings, false)
}

func (m *KubernetesSessionManager) suspendIdleSession(ctx context.Context, sessionID string) error {
	return m.suspendSessionIf(ctx, sessionID, nil, true)
}

func (m *KubernetesSessionManager) podReportsRunning(ctx context.Context, session *KubernetesSession) (running bool, confirmed bool) {
	// The runtime pushes status over its outbound direct-runtime connection.
	// The manager must never probe the loopback-only agent listener through a
	// Kubernetes Service.
	return session.Status() == "running", true
}

func idleSuspendStillDue(running bool, svc *corev1.Service, requireExpiredDeadline bool) error {
	if running {
		return errSessionSuspendNoLongerDue
	}
	if !requireExpiredDeadline {
		return nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, svc.Annotations[sessionSuspendAtAnnotation])
	if err != nil || deadline.After(time.Now()) {
		return errSessionSuspendNoLongerDue
	}
	return nil
}

func (m *KubernetesSessionManager) suspendSessionIf(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings, requireExpiredDeadline bool) error {
	session := m.GetSession(sessionID)
	if session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	ks, ok := session.(*KubernetesSession)
	if !ok {
		return fmt.Errorf("session suspend is only supported by the Kubernetes session manager")
	}
	if session.Status() == "suspended" {
		return nil
	}
	if running, _ := m.podReportsRunning(ctx, ks); running {
		return fmt.Errorf("session is busy")
	}
	svc, claim, acquired, err := m.acquireSessionSuspendOwnership(ctx, ks.ServiceName(), false)
	if err != nil {
		return fmt.Errorf("acquire session suspend ownership: %w", err)
	}
	if !acquired {
		return nil
	}
	running, _ := m.podReportsRunning(ctx, ks)
	if err := idleSuspendStillDue(running, svc, requireExpiredDeadline); err != nil {
		_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), svc.Name, claim)
		return err
	}
	saved := false
	if m.requiresSessionCheckpoint(ks) {
		if err := m.checkpointSessionStateWithSettings(ctx, sessionID, "", settings, true); err != nil {
			_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), svc.Name, claim)
			return fmt.Errorf("checkpoint session state: %w", err)
		}
		saved = true
		current, err := m.client.CoreV1().Services(m.namespace).Get(ctx, svc.Name, metav1.GetOptions{})
		if err != nil {
			_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), svc.Name, claim)
			return fmt.Errorf("recheck session suspend: %w", err)
		}
		running, _ := m.podReportsRunning(ctx, ks)
		if err := idleSuspendStillDue(running, current, requireExpiredDeadline); err != nil {
			_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), svc.Name, claim)
			return err
		}
	}
	if err := m.persistSuspendSettings(ctx, sessionID, settings, saved); err != nil {
		_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), svc.Name, claim)
		return fmt.Errorf("persist suspend settings: %w", err)
	}
	return m.suspendSessionWorkloadOwned(ctx, sessionID, svc, claim)
}

// SuspendSessionOnTermination is called by a PVC-backed session Pod after it
// receives SIGTERM and flushes its local agent state to the volume. It bypasses
// the ordinary busy/checkpoint checks because the terminating Pod has already
// stopped its agent process and cannot continue serving work. Deleting the
// Deployment prevents its controller from replacing an evicted Pod before the
// user explicitly resumes the session.
func (m *KubernetesSessionManager) SuspendSessionOnTermination(ctx context.Context, sessionID string) error {
	if !m.isPVCEnabled() {
		return fmt.Errorf("termination suspend requires a PVC-backed session")
	}
	serviceName := fmt.Sprintf("agentapi-session-%s-svc", sessionID)
	if session, ok := m.GetSession(sessionID).(*KubernetesSession); ok && session != nil {
		if session.Status() == "suspended" {
			return nil
		}
		serviceName = session.ServiceName()
	}
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		// Explicit session deletion removes the Service before the Pod finishes
		// its SIGTERM handler. There is nothing left to suspend in that case.
		return nil
	}
	if err != nil {
		return err
	}
	ownedSvc, claim, acquired, err := m.acquireSessionSuspendOwnership(ctx, svc.Name, false)
	if err != nil {
		return err
	}
	if !acquired {
		return nil
	}
	if err := m.persistSuspendSettings(ctx, sessionID, nil, m.config.SessionPersistence.Backend != ""); err != nil {
		_ = m.releaseSessionSuspendOwnership(context.WithoutCancel(ctx), ownedSvc.Name, claim)
		return fmt.Errorf("persist suspend settings: %w", err)
	}
	return m.suspendSessionWorkloadOwned(ctx, sessionID, ownedSvc, claim)
}

func (m *KubernetesSessionManager) acquireSessionSuspendOwnership(ctx context.Context, serviceName string, allowRestart bool) (*corev1.Service, string, bool, error) {
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if err != nil {
		return nil, "", false, err
	}
	if !allowRestart && svc.Annotations[restartHoldAnnotation] == "true" {
		return svc, "", false, errSessionRestartInProgress
	}
	now := time.Now()
	owner := svc.Annotations[sessionSuspendOwnerAnnotation]
	expiresAt, parseErr := time.Parse(time.RFC3339Nano, svc.Annotations[sessionSuspendOwnerExpiresAtAnnotation])
	if owner != "" && parseErr == nil && expiresAt.After(now) {
		return svc, "", false, nil
	}
	claim := m.podID + "/" + uuid.NewString()
	updated := svc.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[sessionSuspendOwnerAnnotation] = claim
	updated.Annotations[sessionSuspendOwnerExpiresAtAnnotation] = now.Add(sessionSuspendOwnershipTTL).UTC().Format(time.RFC3339Nano)
	updated, err = m.client.CoreV1().Services(m.namespace).Update(ctx, updated, metav1.UpdateOptions{})
	if errors.IsConflict(err) {
		return svc, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return updated, claim, true, nil
}

func (m *KubernetesSessionManager) releaseSessionSuspendOwnership(ctx context.Context, serviceName, claim string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if svc.Annotations[sessionSuspendOwnerAnnotation] != claim {
			return nil
		}
		updated := svc.DeepCopy()
		delete(updated.Annotations, sessionSuspendOwnerAnnotation)
		delete(updated.Annotations, sessionSuspendOwnerExpiresAtAnnotation)
		_, err = m.client.CoreV1().Services(m.namespace).Update(ctx, updated, metav1.UpdateOptions{})
		return err
	})
}

func (m *KubernetesSessionManager) requiresSessionCheckpoint(session *KubernetesSession) bool {
	if m.config.SessionPersistence.Backend == "" || session == nil || session.Request() == nil {
		return false
	}
	agentType := session.Request().AgentType
	return agentType == "claude-acp" || agentType == "codex-acp"
}

func (m *KubernetesSessionManager) checkpointSessionState(ctx context.Context, sessionID string, snapshotID ...string) error {
	templateID := ""
	if len(snapshotID) > 0 {
		templateID = snapshotID[0]
	}
	return m.checkpointSessionStateWithSettings(ctx, sessionID, templateID, nil, false)
}

func (m *KubernetesSessionManager) checkpointSessionStateWithSettings(ctx context.Context, sessionID, templateID string, override *sessionsettings.SessionSettings, parkHerdr bool) error {
	if session, ok := m.GetSession(sessionID).(*KubernetesSession); ok && session != nil {
		settings := session.ProvisionSettings()
		if override != nil {
			settings = m.normalizeProvisionSettings(override)
		}
		// Claimed stock sessions and sessions reconstructed by another replica
		// intentionally have no in-memory request. Their canonical settings
		// Secret retains the parent runtime credentials needed for checkpointing.
		if settings == nil || settings.ParentRuntime == nil {
			if persisted, err := m.CurrentSessionSettings(ctx, sessionID); err == nil {
				settings = persisted
			}
		}
		if settings != nil && settings.ParentRuntime != nil && settings.ParentRuntime.Enabled {
			return requestParentSessionCheckpoint(ctx, settings.ParentRuntime, templateID, parkHerdr)
		}
	}
	store := m.connectedSessionControlStore(ctx, sessionID)
	if store == nil {
		return fmt.Errorf("session control is unavailable")
	}
	commandID := uuid.NewString()
	payload, _ := json.Marshal(map[string]interface{}{"snapshot_id": templateID, "park_herdr": parkHerdr})
	if _, err := store.EnqueueCommand(ctx, sessionID, coresessioncontrol.Command{ID: commandID, Type: "checkpoint_session_state", Payload: payload, CreatedAt: time.Now().UTC()}); err != nil {
		return err
	}
	cursor := "0-0"
	for {
		events, err := store.ReadEvents(ctx, sessionID, cursor, 30*time.Second, 100)
		if err != nil {
			return err
		}
		for _, event := range events {
			if event.CommandID != commandID {
				continue
			}
			if event.Type == "command_completed" {
				return nil
			}
			if event.Type == "command_failed" {
				var payload struct {
					Error  string `json:"error"`
					Reason string `json:"reason"`
				}
				_ = json.Unmarshal(event.Payload, &payload)
				switch payload.Reason {
				case "setup_in_progress":
					return errSessionSetupInProgress
				case "setup_failed":
					return errSessionSetupFailed
				}
				if payload.Error == "" {
					payload.Error = "checkpoint command failed"
				}
				return fmt.Errorf("%s", payload.Error)
			}
		}
		if len(events) > 0 {
			cursor = events[len(events)-1].StreamID
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// CheckpointSessionState exposes checkpointing without suspending the workload.
func (m *KubernetesSessionManager) CheckpointSessionState(ctx context.Context, sessionID string) error {
	session, ok := m.GetSession(sessionID).(*KubernetesSession)
	if !ok || session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	// Stock sessions and sessions reconstructed by another manager replica do
	// not retain their original RunServerRequest. The public template endpoint
	// has already restricted this operation to ACP sessions, so a missing
	// request must not make an otherwise persistent session look unsupported.
	if !m.config.Workspace.Enabled {
		return fmt.Errorf("workspace snapshots are disabled")
	}
	if req := session.Request(); req != nil && req.AgentType != "" && req.AgentType != "claude-acp" && req.AgentType != "codex-acp" {
		return fmt.Errorf("session context templates require a persistent ACP session")
	}
	return m.checkpointSessionState(ctx, sessionID)
}

func (m *KubernetesSessionManager) CreateSessionContextSnapshot(ctx context.Context, sessionID, snapshotID string) error {
	if !m.config.Workspace.Enabled {
		return fmt.Errorf("workspace snapshots are disabled")
	}
	if !isTemplateSnapshotID(snapshotID) {
		return fmt.Errorf("invalid template snapshot ID")
	}
	return m.checkpointSessionState(ctx, sessionID, snapshotID)
}

func requestParentSessionCheckpoint(ctx context.Context, runtime *sessionsettings.ParentRuntimeConfig, snapshotID string, parkHerdr bool) error {
	endpoint := strings.TrimRight(runtime.Endpoint, "/") + "/internal/session-runtime/" + url.PathEscape(runtime.SessionID) + "/checkpoint?generation=" + strconv.FormatInt(runtime.Generation, 10)
	if snapshotID != "" {
		endpoint += "&snapshot_id=" + url.QueryEscape(snapshotID)
	}
	if parkHerdr {
		endpoint += "&park_herdr=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	if runtime.CheckpointToken != "" {
		req.Header.Set("X-Checkpoint-Token", runtime.CheckpointToken)
	} else {
		req.Header.Set("Authorization", "Bearer "+runtime.Token)
	}
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusTooEarly:
		return errSessionSetupInProgress
	case http.StatusFailedDependency:
		return errSessionSetupFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("parent checkpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (m *KubernetesSessionManager) runSessionSuspendReconciler(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		m.reconcileSessionSuspends(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *KubernetesSessionManager) reconcileSessionSuspends(ctx context.Context) {
	services, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: m.managerScopedSelector("agentapi.proxy/session-id")})
	if err != nil {
		log.Printf("[K8S_SESSION] Failed to list session suspend timers: %v", err)
		return
	}
	now := time.Now()
	for i := range services.Items {
		svc := &services.Items[i]
		if svc.Annotations[restartHoldAnnotation] == "true" {
			continue
		}
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID != "" {
			// Suspended workloads have no Pod/Deployment watcher to recreate their
			// in-memory session. Restore them from the canonical Service so manager
			// heartbeats can propagate the suspended lifecycle state upstream.
			_ = m.GetSession(sessionID)
		}
		if isStockService(svc) {
			m.clearStockSuspendTimer(ctx, svc)
			continue
		}
		if svc.Annotations[sessionSuspendAtAnnotation] == "" && svc.Annotations[sessionSuspendedAtAnnotation] == "" {
			// A claimed stock runner can already have its allocation policy while
			// still missing a deadline: ready raced with removal of the stock label.
			// Reconcile both an unknown policy and an enabled policy without a timer.
			policyEnabled, policyKnown := svc.Annotations[sessionAutoSuspendEnabledAnnotation]
			if !policyKnown || policyEnabled == "true" {
				if sessionID != "" {
					if err := m.ScheduleSessionSuspend(ctx, sessionID); err != nil {
						log.Printf("[K8S_SESSION] Failed to initialize suspend timer for session %s: %v", sessionID, err)
					}
				}
				continue
			}
		}
		deadline, err := time.Parse(time.RFC3339Nano, svc.Annotations[sessionSuspendAtAnnotation])
		if err != nil || deadline.After(now) {
			continue
		}
		if sessionID == "" {
			continue
		}
		if ks, ok := m.GetSession(sessionID).(*KubernetesSession); ok && ks != nil && ks.Status() != "suspended" {
			running, confirmed := m.podReportsRunning(ctx, ks)
			if running {
				// A newer turn started before the old deadline. Move the deadline out;
				// its Stop hook will replace this with the exact turn-end deadline.
				_ = m.ScheduleSessionSuspend(ctx, sessionID)
				continue
			}
			if !confirmed && now.Sub(deadline) < podRuntimeStatusUnknownGrace {
				log.Printf("[K8S_SESSION] Idle suspend of session %s postponed: pod did not report its runtime status", sessionID)
				continue
			}
		}
		err = m.suspendIdleSession(ctx, sessionID)
		switch {
		case err == nil:
		case stderrors.Is(err, errSessionSuspendNoLongerDue):
			log.Printf("[K8S_SESSION] Idle suspend of session %s cancelled: %v", sessionID, err)
		case stderrors.Is(err, errSessionSetupInProgress):
			log.Printf("[K8S_SESSION] Idle suspend of session %s postponed: %v", sessionID, err)
			_ = m.ScheduleSessionSuspend(ctx, sessionID)
		case stderrors.Is(err, errSessionSetupFailed):
			log.Printf("[K8S_SESSION] Idle suspend of session %s skipped: %v", sessionID, err)
			if ks, ok := m.GetSession(sessionID).(*KubernetesSession); ok && ks != nil && ks.Status() != "error" {
				ks.SetStatusMessage(err.Error())
				ks.SetStatus("error")
			}
			_ = m.ScheduleSessionSuspend(ctx, sessionID)
		default:
			log.Printf("[K8S_SESSION] Failed to suspend session %s: %v", sessionID, err)
		}
	}
}

func isStockService(svc *corev1.Service) bool {
	_, ok := svc.Labels["agentapi.proxy/stock"]
	return ok
}

func (m *KubernetesSessionManager) clearStockSuspendTimer(ctx context.Context, svc *corev1.Service) {
	if svc.Annotations[sessionSuspendedAtAnnotation] != "" {
		return
	}
	keys := []string{sessionSuspendAtAnnotation, sessionAutoSuspendEnabledAnnotation, sessionAutoSuspendIdleSecondsAnnotation}
	updated := svc.DeepCopy()
	changed := false
	for _, key := range keys {
		if _, ok := updated.Annotations[key]; ok {
			delete(updated.Annotations, key)
			changed = true
		}
	}
	if !changed {
		return
	}
	if _, err := m.client.CoreV1().Services(m.namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil && !errors.IsConflict(err) {
		log.Printf("[K8S_SESSION] Failed to clear suspend timer on stock session %s: %v", svc.Labels["agentapi.proxy/session-id"], err)
	}
}

func (m *KubernetesSessionManager) suspendSessionWorkload(ctx context.Context, sessionID string, svc *corev1.Service) error {
	ownedSvc, claim, acquired, err := m.acquireSessionSuspendOwnership(ctx, svc.Name, true)
	if err != nil {
		return err
	}
	if !acquired {
		return nil
	}
	return m.suspendSessionWorkloadOwned(ctx, sessionID, ownedSvc, claim)
}

func (m *KubernetesSessionManager) suspendSessionWorkloadOwned(ctx context.Context, sessionID string, svc *corev1.Service, claim string) error {
	// Mark the session before deleting its workload so the deployment watcher
	// cannot race with suspension and replace the canonical state with stopped.
	if session := m.GetSession(sessionID); session != nil {
		if ks, ok := session.(*KubernetesSession); ok {
			ks.SetStatus("suspended")
		}
	}
	workloadName := strings.TrimSuffix(svc.Name, "-svc")
	if m.isPVCEnabled() {
		err := m.client.AppsV1().Deployments(m.namespace).Delete(ctx, workloadName, metav1.DeleteOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return err
		}
	} else {
		err := m.client.CoreV1().Pods(m.namespace).Delete(ctx, workloadName, metav1.DeleteOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return err
		}
	}
	suspendedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := m.client.CoreV1().Services(m.namespace).Get(ctx, svc.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if claim != "" && current.Annotations[sessionSuspendOwnerAnnotation] != claim {
			return fmt.Errorf("session suspend ownership was lost")
		}
		updated := current.DeepCopy()
		if updated.Annotations == nil {
			updated.Annotations = map[string]string{}
		}
		delete(updated.Annotations, sessionSuspendAtAnnotation)
		delete(updated.Annotations, sessionSuspendOwnerAnnotation)
		delete(updated.Annotations, sessionSuspendOwnerExpiresAtAnnotation)
		updated.Annotations[sessionSuspendedAtAnnotation] = suspendedAt
		_, err = m.client.CoreV1().Services(m.namespace).Update(ctx, updated, metav1.UpdateOptions{})
		return err
	}); err != nil {
		return err
	}
	log.Printf("[K8S_SESSION] Suspended session %s; canonical state retained for lazy resume", sessionID)
	return nil
}

func resolveKubernetesNamespace(candidates ...string) string {
	for _, candidate := range candidates {
		if namespace := strings.TrimSpace(candidate); namespace != "" {
			return namespace
		}
	}
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if namespace := strings.TrimSpace(string(data)); namespace != "" {
			return namespace
		}
	}
	return "default"
}

// SetStatusEventRepository injects a StatusEventRepository for cross-pod status
// synchronisation.  It must be called before the manager starts handling traffic.
// If repo is nil the existing no-op fallback is kept.
func (m *KubernetesSessionManager) SetStatusEventRepository(repo portrepos.StatusEventRepository) {
	if repo == nil {
		return
	}
	m.statusEventRepo = repo
	log.Printf("[K8S_SESSION] StatusEventRepository configured (podID=%s)", m.podID)

	// Start the Redis subscriber goroutine that fans out cross-pod events to
	// local SSE subscribers.
	go m.runStatusSubscriber(m.statusSubCtx)
}

// SetSessionListCacheRepository injects a SessionListCacheRepository for
// short-lived session-list caching.  Must be called before the manager starts
// handling traffic.  If repo is nil the call is ignored.
func (m *KubernetesSessionManager) SetSessionListCacheRepository(repo portrepos.SessionListCacheRepository) {
	if repo == nil {
		return
	}
	m.sessionListCacheRepo = repo
	log.Printf("[K8S_SESSION] SessionListCacheRepository configured")
}

// runStatusSubscriber subscribes to the global status-change channel and
// forwards incoming events to local in-process SSE subscribers.
// Events that originated from this pod are ignored (self-dedup).
func (m *KubernetesSessionManager) runStatusSubscriber(ctx context.Context) {
	log.Printf("[K8S_SESSION] Starting cross-pod status subscriber (podID=%s)", m.podID)
	for {
		ch, err := m.statusEventRepo.SubscribeGlobal(ctx)
		if err != nil {
			if ctx.Err() != nil {
				log.Printf("[K8S_SESSION] Status subscriber context cancelled, stopping")
				return
			}
			log.Printf("[K8S_SESSION] Failed to subscribe to global status channel, retrying in 5s: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		log.Printf("[K8S_SESSION] Cross-pod status subscriber connected")
		m.consumeStatusEvents(ctx, ch)
		if ctx.Err() != nil {
			return
		}
		// Channel closed — reconnect after a short back-off.
		log.Printf("[K8S_SESSION] Status subscriber channel closed, reconnecting in 3s")
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// consumeStatusEvents reads events from ch until it is closed or ctx is cancelled.
// Events from this pod are silently discarded to avoid duplicate broadcasts.
func (m *KubernetesSessionManager) consumeStatusEvents(ctx context.Context, ch <-chan portrepos.StatusChangeEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			// Skip events that were published by this pod — we already broadcast
			// those locally at the time of the status change.
			if evt.PodID == m.podID {
				continue
			}
			log.Printf("[K8S_SESSION] Cross-pod status event: session=%s status=%s from=%s",
				evt.SessionID, evt.Status, evt.PodID)

			// Update in-memory status if the session is loaded on this pod.
			m.mutex.RLock()
			session, exists := m.sessions[evt.SessionID]
			m.mutex.RUnlock()
			status, valid := entities.NormalizeSessionStatus(evt.Status)
			if !valid || evt.UpdatedAt.IsZero() {
				log.Printf("[K8S_SESSION] Ignoring invalid cross-pod status event: session=%s status=%q updated_at=%s",
					evt.SessionID, evt.Status, evt.UpdatedAt)
				continue
			}
			if exists && !session.SetStatusSilentAt(status, evt.UpdatedAt) {
				continue
			}

			// Forward to local SSE subscribers only.
			// IMPORTANT: do NOT call broadcastStatusChange here because that
			// function also re-publishes to Redis, which would create an infinite
			// feedback loop across pods (Pod B re-publishes → Pod C processes →
			// Pod C re-publishes → Pod A processes → ...).
			m.broadcastStatusChangeLocal(evt.SessionID, status, evt.UpdatedAt)
		}
	}
}

// StopStatusSubscriber cancels the background Redis subscriber goroutine.
// Should be called on graceful shutdown.
func (m *KubernetesSessionManager) StopStatusSubscriber() {
	if m.statusSubCancel != nil {
		m.statusSubCancel()
	}
}

// allocateSessionDirect creates or adopts Kubernetes resources for a session.
// It first attempts to use a pre-warmed stock session (labeled agentapi.proxy/stock=true).
// If no stock is available, a new session is created from scratch.
func (m *KubernetesSessionManager) allocateSessionDirect(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	return telemetry.Operation(ctx, "services.KubernetesSessionManager.allocateSessionDirect", func(ctx context.Context) (entities.Session, error) {
		return m.allocateSessionResources(ctx, id, req, webhookPayload)
	})
}

func (m *KubernetesSessionManager) allocateSessionResources(ctx context.Context, id string, req *entities.RunServerRequest, webhookPayload []byte) (entities.Session, error) {
	if _, requested := req.Tags[coreRunner.WorkloadIdentityTag]; requested {
		return nil, coreRunner.ErrUnauthorized
	}
	m.refreshConfig()
	if err := m.prepareModelConnections(ctx, req); err != nil {
		return nil, err
	}
	req.AgentType = m.resolveAutoAgentType(ctx, req)
	req.AgentType = supportedAgentTypeOrDefault(req.AgentType)
	req.Storages = filterManagedStoragesForAgent(req.Storages, req.AgentType)
	applySelectedAgentDefaultModel(req)
	if err := validateMountedCompatibleAPIModel(req); err != nil {
		return nil, err
	}
	applySandboxDefaults(req)

	// Storage volumes cannot be added to an already-running stock Pod. Only
	// storage-free requests are eligible for stock adoption.
	if len(req.Storages) == 0 {
		if stockSvc, err := m.findStockSession(ctx, sessionRequirements(req)); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to search for stock sessions: %v", err)
		} else if stockSvc != nil {
			claimedSvc, claimErr := m.claimStockService(ctx, stockSvc)
			if claimErr != nil {
				log.Printf("[K8S_SESSION] Stock session claim failed (concurrent claim?), falling back to new session creation: %v", claimErr)
			} else {
				log.Printf("[K8S_SESSION] Found stock session %s, adopting for new request", claimedSvc.Labels["agentapi.proxy/session-id"])
				return m.adoptStockSession(ctx, req, webhookPayload, claimedSvc)
			}
		}
	}

	// Create session context
	sessionCtx, cancel := context.WithCancel(context.Background())

	// Generate resource names
	deploymentName := fmt.Sprintf("agentapi-session-%s", id)
	serviceName := fmt.Sprintf("agentapi-session-%s-svc", id)
	pvcName := fmt.Sprintf("agentapi-session-%s-pvc", id)

	// Create KubernetesSession using constructor
	session := NewKubernetesSession(
		id,
		req,
		deploymentName,
		serviceName,
		pvcName,
		m.namespace,
		m.k8sConfig.BasePort,
		cancel,
		webhookPayload,
	)
	// Register proxy-wide status change broadcaster
	session.statusChangeCallback = m.broadcastStatusChange

	// Store session
	m.mutex.Lock()
	m.sessions[id] = session
	m.mutex.Unlock()

	log.Printf("[K8S_SESSION] Creating session %s in namespace %s", id, m.namespace)

	// Create Service first. It is the canonical session resource and owns every
	// other per-session Kubernetes resource through ownerReferences.
	if err := m.createService(ctx, session); err != nil {
		m.cleanupSession(id)
		return nil, fmt.Errorf("failed to create Service: %w", err)
	}
	log.Printf("[K8S_SESSION] Created Service %s for session %s", serviceName, id)

	// Create PVC if enabled
	if m.isPVCEnabled() {
		if err := m.createPVC(ctx, session); err != nil {
			if delErr := m.deleteSessionResources(ctx, session); delErr != nil {
				log.Printf("[K8S_SESSION] Failed to cleanup resources after PVC creation failure: %v", delErr)
			}
			m.cleanupSession(id)
			return nil, fmt.Errorf("failed to create PVC: %w", err)
		}
		log.Printf("[K8S_SESSION] Created PVC %s for session %s", pvcName, id)
	} else {
		log.Printf("[K8S_SESSION] PVC disabled, using EmptyDir for session %s", id)
	}
	// Cache initial message as description
	if req.InitialMessage != "" {
		session.SetDescription(req.InitialMessage)
	}

	// Ensure service account exists for team-scoped sessions (best-effort)
	if req.Scope == entities.ScopeTeam && req.TeamID != "" && m.serviceAccountEnsurer != nil {
		if err := m.serviceAccountEnsurer.EnsureServiceAccount(ctx, req.TeamID); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to ensure service account for team %s: %v", req.TeamID, err)
			// Continue anyway - session will work without service account
		}
	}

	// Build session settings once for the provision request and restart Secret.
	// When req.ProvisionSettings is provided (small-cluster / forwarding mode), use it
	// directly instead of resolving secrets from this cluster.
	var sessionSettings *sessionsettings.SessionSettings
	if req.ProvisionSettings != nil {
		sessionSettings = m.normalizeProvisionSettings(req.ProvisionSettings)
	} else {
		sessionSettings = m.buildSessionSettings(ctx, session, req, webhookPayload)
	}
	if len(webhookPayload) > 0 {
		sessionSettings.WebhookPayload = string(webhookPayload)
	}

	session.SetProvisionSettings(sessionSettings)
	// Persist restart settings before creating the provision request or workload.
	// A Pod can be evicted at any point after the workload is created; waiting for
	// the first provisioning cycle to finish leaves such a replacement unable to
	// auto-provision itself.
	if err := m.createSessionSettingsSecretFromSettings(ctx, session, req, sessionSettings); err != nil {
		if delErr := m.deleteSessionResources(ctx, session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after settings secret creation failure: %v", delErr)
		}
		m.cleanupSession(id)
		return nil, fmt.Errorf("failed to create session settings secret: %w", err)
	}
	if err := m.CreateProvisionRequest(ctx, session); err != nil {
		if delErr := m.deleteSessionResources(ctx, session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after provision request creation failure: %v", delErr)
		}
		m.cleanupSession(id)
		return nil, fmt.Errorf("failed to create provision request: %w", err)
	}

	// Create workload. PVC-backed sessions use a Deployment for restart recovery;
	// ephemeral EmptyDir sessions use a Pod with restartPolicy=Never.
	if err := m.createSessionWorkload(ctx, session, req); err != nil {
		if delErr := m.deleteSessionResources(ctx, session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after workload creation failure: %v", delErr)
		}
		m.cleanupSession(id)
		return nil, fmt.Errorf("failed to create session workload: %w", err)
	}
	log.Printf("[K8S_SESSION] Created workload %s for session %s", deploymentName, id)

	// Start watching session in background
	go m.watchSession(sessionCtx, session)

	// Log session start
	repository := ""
	if req.RepoInfo != nil {
		repository = req.RepoInfo.FullName
	}
	if err := m.logger.LogSessionStart(id, repository); err != nil {
		log.Printf("[K8S_SESSION] Failed to log session start: %v", err)
	}

	// Invalidate session-list cache so the new session appears immediately in
	// every label-selector scoped list it belongs to.
	if m.sessionListCacheRepo != nil {
		if err := m.sessionListCacheRepo.InvalidateSessionListCache(context.Background(), m.namespace); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to invalidate session list cache after create: %v", err)
		}
	}

	log.Printf("[K8S_SESSION] Session %s created successfully", id)
	return session, nil
}

// CreateStockSession creates a pre-warmed stock session (Deployment + Service)
// without creating a provision request. The pod starts agent-provisioner and
// waits for adoption, at which point adoptStockSession creates the request.
// Note: Sandbox (network filter) and scia sidecar are always enabled.
func (m *KubernetesSessionManager) CreateStockSession(ctx context.Context, dind bool) error {
	return m.CreateStockSessionForPool(ctx, "", dind)
}

func (m *KubernetesSessionManager) CreateStockSessionForPool(ctx context.Context, pool string, dind bool) error {
	return m.createStockSessionForPool(ctx, pool, dind, nil)
}

func (m *KubernetesSessionManager) createStockSessionForPool(ctx context.Context, pool string, dind bool, identity *coreRunner.WorkloadIdentityRunner) error {
	m.refreshConfig()
	podTemplateHash, err := m.stockPodTemplateHash(ctx, dind)
	if err != nil {
		return fmt.Errorf("failed to resolve stock pod template hash: %w", err)
	}
	id := uuid.New().String()
	deploymentName := fmt.Sprintf("agentapi-session-%s", id)
	serviceName := fmt.Sprintf("agentapi-session-%s-svc", id)
	pvcName := fmt.Sprintf("agentapi-session-%s-pvc", id)

	_, cancel := context.WithCancel(context.Background())

	// Stock sessions have no owner; the minimal request holds pod capabilities only.
	// Sandbox is always enabled; only DinD is configurable.
	minimalReq := &entities.RunServerRequest{
		Sandbox: stockSandboxParams(),
	}
	m.mutex.RLock()
	parentURL := m.runnerParentURL
	m.mutex.RUnlock()
	if pool != "" && parentURL != "" {
		runnerToken, registerErr := m.registerSessionRunner(ctx, id, pool, dind, identity)
		if registerErr != nil {
			cancel()
			return fmt.Errorf("register stock session runner: %w", registerErr)
		}
		minimalReq.Environment = map[string]string{
			"AGENTAPI_SESSION_RUNNER_POOL":  pool,
			"AGENTAPI_SESSION_RUNNER_ID":    id,
			"AGENTAPI_SESSION_RUNNER_TOKEN": runnerToken,
			"PROVISIONER_PROXY_URL":         parentURL,
		}
	}
	if dind {
		minimalReq.Docker = &entities.DockerParams{Enabled: true}
	}

	session := NewKubernetesSession(id, minimalReq, deploymentName, serviceName, pvcName,
		m.namespace, m.k8sConfig.BasePort, cancel, nil)
	session.SetIsStock(true)
	session.workloadIdentity = identity

	// Create the Service first so stock resources can reference it as owner.
	// Keep it out of the available stock pool until the workload is created.
	stockLabels := m.buildLabels(session)
	stockLabels["agentapi.proxy/stock"] = "creating"
	stockLabels[stockPodTemplateHashLabel] = podTemplateHash
	if pool != "" {
		stockLabels["agentapi.proxy/session-pool"] = pool
	}
	if err := m.createServiceWithLabels(ctx, session, stockLabels); err != nil {
		cancel()
		return fmt.Errorf("failed to create stock service: %w", err)
	}
	if minimalReq.Environment["AGENTAPI_SESSION_RUNNER_TOKEN"] != "" {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: runnerCredentialSecretName(id), Namespace: m.namespace, Labels: m.buildLabels(session), OwnerReferences: m.sessionServiceOwnerReferences(ctx, id)},
			Type:       corev1.SecretTypeOpaque,
			StringData: map[string]string{"runner-token": minimalReq.Environment["AGENTAPI_SESSION_RUNNER_TOKEN"]},
		}
		if _, err := m.client.CoreV1().Secrets(m.namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			_ = m.cleanupFailedStockCreation(ctx, session)
			cancel()
			return fmt.Errorf("create runner credential Secret: %w", err)
		}
	}

	// Create PVC if enabled (required for Deployment volume mounts).
	if m.isPVCEnabled() {
		if err := m.createPVC(ctx, session); err != nil {
			if delErr := m.cleanupFailedStockCreation(ctx, session); delErr != nil {
				log.Printf("[K8S_SESSION] Failed to cleanup resources after stock PVC creation failure: %v", delErr)
			}
			cancel()
			return fmt.Errorf("failed to create stock PVC: %w", err)
		}
	}

	if err := m.createSessionWorkload(ctx, session, minimalReq); err != nil {
		if delErr := m.cleanupFailedStockCreation(ctx, session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after stock workload creation failure: %v", delErr)
		}
		cancel()
		return fmt.Errorf("failed to create stock workload: %w", err)
	}

	// Creating the Kubernetes resources and publishing them as allocatable stock
	// are deliberately separate operations. Pod startup can take longer than an
	// HTTP proxy's request timeout, but the Service's stock=creating label is a
	// durable reservation that can be reconciled or purged after a manager
	// restart. Complete readiness and publication independently of the request.
	go m.publishStockSession(session, cancel, dind)
	return nil
}

func (m *KubernetesSessionManager) publishStockSession(session *KubernetesSession, cancel context.CancelFunc, dind bool) {
	// Do not publish the stock session to allocators until every container is
	// ready. In particular, adoption immediately POSTs the sandbox policy to the
	// provisioner. Marking the Service stock=true before its readiness probe has
	// passed lets a concurrent allocation claim it while port 9001 is still
	// closed, causing the allocation (and the newly claimed stock session) to be
	// deleted.
	if err := m.waitForSessionWorkloadReady(context.Background(), session); err != nil {
		if delErr := m.cleanupStockSessionResources(session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after stock workload readiness failure: %v", delErr)
		}
		cancel()
		log.Printf("[K8S_SESSION] Stock session %s did not become ready: %v", session.ID(), err)
		return
	}

	published, err := m.markStockServiceReady(context.Background(), session.ServiceName())
	if err != nil {
		if delErr := m.cleanupStockSessionResources(session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup resources after stock service update failure: %v", delErr)
		}
		cancel()
		log.Printf("[K8S_SESSION] Failed to mark stock session %s ready: %v", session.ID(), err)
		return
	}
	if !published {
		log.Printf("[K8S_SESSION] Stock session %s was allocated before it became ready; leaving its labels unchanged", session.ID())
		return
	}
	log.Printf("[K8S_SESSION] Stock session %s created successfully (dind=%t)",
		session.ID(), dind)
}

func (m *KubernetesSessionManager) markStockServiceReady(ctx context.Context, serviceName string) (bool, error) {
	published := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		published = false
		svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if svc.Labels["agentapi.proxy/stock"] != "creating" {
			return nil
		}
		svc.Labels["agentapi.proxy/stock"] = "true"
		if _, err := m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
			return err
		}
		published = true
		return nil
	})
	return published, err
}

func (m *KubernetesSessionManager) registerSessionRunner(ctx context.Context, runnerID, pool string, dind bool, identity *coreRunner.WorkloadIdentityRunner) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, runnerParentRequestTimeout)
	defer cancel()
	m.mutex.RLock()
	parent, managerID, token := m.runnerParentURL, m.runnerManagerID, m.runnerManagerToken
	m.mutex.RUnlock()
	body, err := json.Marshal(map[string]any{
		"runner_id":         runnerID,
		"workload_identity": identity,
		"pool":              pool,
		"namespace":         m.namespace,
		"capabilities": map[string]string{
			"dind": fmt.Sprintf("%t", dind),
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parent+"/internal/session-runners/register", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Session-Manager-ID", managerID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := instrumentedHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("runner registration returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		RunnerToken string `json:"runner_token"`
		Runner      struct {
			WorkloadIdentity *coreRunner.WorkloadIdentityRunner `json:"workload_identity"`
		} `json:"runner"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.RunnerToken == "" {
		return "", fmt.Errorf("runner registration returned no token")
	}
	if identity != nil && (result.Runner.WorkloadIdentity == nil || *result.Runner.WorkloadIdentity != *identity) {
		return "", fmt.Errorf("parent did not confirm the runner workload identity")
	}
	return result.RunnerToken, nil
}

func runnerCredentialSecretName(sessionID string) string {
	return "agentapi-session-" + sessionID + "-runner"
}

// stockPodTemplateHash builds the effective session Pod template for a stable
// synthetic stock session and hashes it. A stable session ID ensures that
// per-session labels, environment variables, and resource names do not make
// identical templates appear different.
func (m *KubernetesSessionManager) stockPodTemplateHash(ctx context.Context, dind bool) (string, error) {
	const id = "stock-template-hash"
	req := &entities.RunServerRequest{Sandbox: stockSandboxParams()}
	if dind {
		req.Docker = &entities.DockerParams{Enabled: true}
	}
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := NewKubernetesSession(
		id,
		req,
		"agentapi-session-"+id,
		"agentapi-session-"+id+"-svc",
		"agentapi-session-"+id+"-pvc",
		m.namespace,
		m.k8sConfig.BasePort,
		cancel,
		nil,
	)
	session.SetIsStock(true)
	deployment, err := m.buildDeployment(ctx, session, req)
	if err != nil {
		return "", fmt.Errorf("build stock session pod template: %w", err)
	}
	data, err := json.Marshal(deployment.Spec.Template)
	if err != nil {
		return "", fmt.Errorf("marshal stock session pod template: %w", err)
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:16]), nil
}

// PurgeStaleStockSessions removes available stock created by a different
// effective session Pod template. Stock without a recorded hash is treated as
// stale so it is upgraded once after this behavior is deployed.
func (m *KubernetesSessionManager) PurgeStaleStockSessions(ctx context.Context) error {
	m.refreshConfig()
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{
		// Pool inventory has its own lifecycle. The local stock reconciler must
		// never refresh pool runners, even when their pod template is stale.
		LabelSelector: m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,!agentapi.proxy/session-pool"),
	})
	if err != nil {
		return fmt.Errorf("failed to list stock services for template reconciliation: %w", err)
	}

	deletePolicy := metav1.DeletePropagationForeground
	deleteOptions := metav1.DeleteOptions{PropagationPolicy: &deletePolicy}
	var purgeErrs []string
	desiredHashes := make(map[bool]string, 2)
	for i := range svcs.Items {
		svc := &svcs.Items[i]
		stockState := svc.Labels["agentapi.proxy/stock"]
		if stockState == "creating" {
			// Startup time is unbounded for stock sessions. A slow image pull or
			// constrained cluster cannot be repaired by deleting and recreating the
			// same workload, so never purge an in-flight reservation based on age.
			continue
		} else if stockState != "true" {
			continue
		}
		dind := svc.Labels["agentapi.proxy/capability-dind"] == "true"
		if stockState == "true" {
			desiredHash, ok := desiredHashes[dind]
			if !ok {
				desiredHash, err = m.stockPodTemplateHash(ctx, dind)
				if err != nil {
					return fmt.Errorf("calculate stock pod template hash (dind=%t): %w", dind, err)
				}
				desiredHashes[dind] = desiredHash
			}
			stockHash := svc.Labels[stockPodTemplateHashLabel]
			if stockHash == desiredHash {
				continue
			}
			log.Printf("[STOCK_INVENTORY] Recreating stock session %s after pod template hash changed (%q -> %q, dind=%t)", svc.Labels["agentapi.proxy/session-id"], stockHash, desiredHash, dind)
		}
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID == "" {
			purgeErrs = append(purgeErrs, fmt.Sprintf("service %s has no session-id", svc.Name))
			continue
		}
		if stockState == "creating" {
			log.Printf("[STOCK_INVENTORY] Purging stale creating stock session %s (age=%s)", sessionID, time.Since(svc.CreationTimestamp.Time).Round(time.Second))
		}
		if err := m.client.CoreV1().Services(m.namespace).Delete(ctx, svc.Name, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("service %s: %v", svc.Name, err))
		}
		workloadName := fmt.Sprintf("agentapi-session-%s", sessionID)
		if err := m.client.AppsV1().Deployments(m.namespace).Delete(ctx, workloadName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("deployment %s: %v", workloadName, err))
		}
		if err := m.client.CoreV1().Pods(m.namespace).Delete(ctx, workloadName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("pod %s: %v", workloadName, err))
		}
		pvcName := fmt.Sprintf("agentapi-session-%s-pvc", sessionID)
		if err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Delete(ctx, pvcName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("pvc %s: %v", pvcName, err))
		}
	}
	if len(purgeErrs) > 0 {
		return fmt.Errorf("purge stale stock errors: %s", strings.Join(purgeErrs, "; "))
	}
	return nil
}

// ClaimPoolStockSession removes the stock marker from a pool runner's Service
// after the runner accepts an allocation. The Service is the durable local
// source of truth because every session workload owns one, and removing the
// marker keeps active runners out of all stock selectors across manager restarts.
func (m *KubernetesSessionManager) ClaimPoolStockSession(ctx context.Context, sessionID, runnerToken string, settings *sessionsettings.SessionSettings) error {
	settings = settings.StockMetadata()
	var parentRuntime *sessionsettings.ParentRuntimeConfig
	if settings != nil {
		parentRuntime = settings.ParentRuntime
	}
	if parentRuntime == nil || !parentRuntime.Enabled || parentRuntime.Endpoint == "" || parentRuntime.SessionID == "" || parentRuntime.ManagerID == "" || parentRuntime.CheckpointToken == "" || parentRuntime.Generation <= 0 {
		return fmt.Errorf("invalid parent runtime")
	}
	credential, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, runnerCredentialSecretName(sessionID), metav1.GetOptions{})
	if err != nil {
		return ErrInvalidRunnerToken
	}
	expectedToken := credential.Data["runner-token"]
	if len(expectedToken) == 0 || subtle.ConstantTimeCompare(expectedToken, []byte(runnerToken)) != 1 {
		return ErrInvalidRunnerToken
	}
	service, err := m.client.CoreV1().Services(m.namespace).Get(ctx, "agentapi-session-"+sessionID+"-svc", metav1.GetOptions{})
	if err != nil {
		return err
	}
	if revision := service.Labels[workloadIdentityRevisionLabel]; revision != "" {
		current, err := m.AuthorizeWorkloadIdentity(coreRunner.WorkloadIdentitySubject{
			Profile: service.Labels[workloadIdentityProfileLabel],
			Scope:   coreRunner.SubjectType(settings.Session.Scope), UserID: settings.Session.UserID, TeamID: settings.Session.TeamID,
			ResourceTeamID: settings.Session.WorkloadIdentityTeamID,
		})
		if err != nil || current != revision {
			return coreRunner.ErrUnauthorized
		}
		if service.Labels["agentapi.proxy/stock"] == "" {
			// A lost callback response can be retried. Keep the settings of
			// an adopted WIF runner immutable through this endpoint.
			stored, err := m.CurrentSessionSettings(ctx, sessionID)
			if err != nil {
				return err
			}
			if stored.ParentRuntime == nil || stored.ParentRuntime.SessionID != parentRuntime.SessionID ||
				stored.ParentRuntime.Generation != parentRuntime.Generation ||
				subtle.ConstantTimeCompare([]byte(stored.ParentRuntime.CheckpointToken), []byte(parentRuntime.CheckpointToken)) != 1 ||
				stored.Session.UserID != settings.Session.UserID || stored.Session.Scope != settings.Session.Scope ||
				stored.Session.TeamID != settings.Session.TeamID ||
				stored.Session.WorkloadIdentityTeamID != settings.Session.WorkloadIdentityTeamID {
				return coreRunner.ErrUnauthorized
			}
			return nil
		}
	}
	if err := m.PrepareSessionResume(ctx, sessionID, settings); err != nil {
		return fmt.Errorf("persist claimed runner settings: %w", err)
	}
	name := fmt.Sprintf("agentapi-session-%s-svc", sessionID)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if svc.Labels["agentapi.proxy/session-pool"] == "" {
			return fmt.Errorf("session %s is not a pool runner", sessionID)
		}
		delete(svc.Labels, "agentapi.proxy/stock")
		svc.Labels = claimedRunnerIdentityLabels(svc.Labels, settings)
		_, err = m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{})
		return err
	}); err != nil {
		return err
	}
	if err := m.updateClaimedRunnerIdentityLabels(ctx, sessionID, settings); err != nil {
		return err
	}
	// Ready may have been reported while this Service still carried the stock
	// label. In that race ScheduleSessionSuspend intentionally does nothing, so
	// schedule once more after the claim is durable. The reconciler also repairs
	// this state if the best-effort call fails during a transient API outage.
	if err := m.ScheduleSessionSuspend(ctx, sessionID); err != nil {
		log.Printf("[K8S_SESSION] Failed to schedule suspend after claiming stock session %s: %v", sessionID, err)
	}
	return nil
}

func claimedRunnerIdentityLabels(labels map[string]string, settings *sessionsettings.SessionSettings) map[string]string {
	if labels == nil {
		labels = make(map[string]string)
	}
	if settings == nil {
		return labels
	}
	labels["agentapi.proxy/user-id"] = sanitizeLabelValue(settings.Session.UserID)
	scope := settings.Session.Scope
	if scope == "" {
		scope = string(entities.ScopeUser)
	}
	labels["agentapi.proxy/scope"] = scope
	if settings.Session.TeamID == "" {
		delete(labels, "agentapi.proxy/team-id-hash")
	} else {
		labels["agentapi.proxy/team-id-hash"] = hashTeamID(settings.Session.TeamID)
	}
	return labels
}

func (m *KubernetesSessionManager) updateClaimedRunnerIdentityLabels(ctx context.Context, sessionID string, settings *sessionsettings.SessionSettings) error {
	name := fmt.Sprintf("agentapi-session-%s", sessionID)
	if m.isPVCEnabled() {
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			deployment, err := m.client.AppsV1().Deployments(m.namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			deployment.Labels = claimedRunnerIdentityLabels(deployment.Labels, settings)
			_, err = m.client.AppsV1().Deployments(m.namespace).Update(ctx, deployment, metav1.UpdateOptions{})
			return err
		}); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("update claimed runner deployment identity labels: %w", err)
		}
	} else if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		pod, err := m.client.CoreV1().Pods(m.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		pod.Labels = claimedRunnerIdentityLabels(pod.Labels, settings)
		_, err = m.client.CoreV1().Pods(m.namespace).Update(ctx, pod, metav1.UpdateOptions{})
		return err
	}); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("update claimed runner pod identity labels: %w", err)
	}

	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, runnerCredentialSecretName(sessionID), metav1.GetOptions{})
		if err != nil {
			return err
		}
		secret.Labels = claimedRunnerIdentityLabels(secret.Labels, settings)
		_, err = m.client.CoreV1().Secrets(m.namespace).Update(ctx, secret, metav1.UpdateOptions{})
		return err
	}); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("update claimed runner credential identity labels: %w", err)
	}
	return nil
}

// CountStockSessions returns the number of available or currently creating
// (and not being deleted) stock sessions. Creating sessions count as reserved
// inventory so the replenisher does not start another target-sized batch on
// every reconciliation tick while Pods are becoming ready.
// Note: Sandbox (network filter) is always enabled, so only DinD capability is queried.
func (m *KubernetesSessionManager) CountStockSessions(ctx context.Context, dind bool) (int, error) {
	return m.CountStockSessionsForPool(ctx, "", dind)
}

func (m *KubernetesSessionManager) CountStockSessionsForPool(ctx context.Context, pool string, dind bool) (int, error) {
	return m.countStockSessionsForPool(ctx, pool, dind, "")
}

func (m *KubernetesSessionManager) countStockSessionsForPool(ctx context.Context, pool string, dind bool, revision string) (int, error) {
	// Sandbox is always enabled (capability-sandbox=true)
	selector := fmt.Sprintf(
		"agentapi.proxy/stock in (true,creating),app.kubernetes.io/managed-by=agentapi-proxy,agentapi.proxy/capability-sandbox=true,agentapi.proxy/capability-dind=%t",
		dind,
	)
	if pool != "" {
		selector += ",agentapi.proxy/session-pool=" + pool
	} else {
		selector += ",!agentapi.proxy/session-pool"
	}
	if revision == "" {
		selector += ",!" + workloadIdentityRevisionLabel
	} else {
		selector += "," + workloadIdentityRevisionLabel + "=" + revision
	}
	selector = m.managerScopedSelector(selector)
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to list stock services: %w", err)
	}
	allocatedRunnerIDs, err := m.allocatedRunnerIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to resolve allocated runners while counting stock: %w", err)
	}
	allocated := make(map[string]struct{}, len(allocatedRunnerIDs))
	for _, id := range allocatedRunnerIDs {
		allocated[id] = struct{}{}
	}
	count := 0
	for i := range svcs.Items {
		if svcs.Items[i].DeletionTimestamp != nil {
			continue
		}
		// Direct-runtime runners intentionally retain their local stock labels
		// after allocation. The parent runner registry is authoritative for their
		// allocation state; counting these Services as idle suppresses pool
		// replenishment even though they cannot accept another session.
		if _, isAllocated := allocated[svcs.Items[i].Labels["agentapi.proxy/session-id"]]; !isAllocated {
			count++
		}
	}
	return count, nil
}

// CountRunnerSessionsForPool counts all live runner Services, including claimed
// sessions. It is used to enforce a pool's total concurrency limit.
func (m *KubernetesSessionManager) CountRunnerSessionsForPool(ctx context.Context, pool string) (int, error) {
	selector := m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,agentapi.proxy/session-pool=" + pool)
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return 0, fmt.Errorf("failed to list runner services: %w", err)
	}
	count := 0
	for i := range svcs.Items {
		if svcs.Items[i].DeletionTimestamp == nil {
			count++
		}
	}
	return count, nil
}

// ListRunnerSessionIDs returns the IDs of all runner workloads currently backed
// by a live Service in this manager's namespace.
func (m *KubernetesSessionManager) ListRunnerSessionIDs(ctx context.Context) ([]string, error) {
	selector := m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session,agentapi.proxy/session-pool")
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to list runner services: %w", err)
	}
	ids := make([]string, 0, len(svcs.Items))
	for i := range svcs.Items {
		if svcs.Items[i].DeletionTimestamp != nil {
			continue
		}
		if id := svcs.Items[i].Labels["agentapi.proxy/session-id"]; id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// RunnerStatusCounts returns the local runner inventory grouped into the
// operator-facing idle, running and offline states.
func (m *KubernetesSessionManager) RunnerStatusCounts(ctx context.Context) (map[string]int, error) {
	selector := m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session,agentapi.proxy/session-pool")
	services, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("list runner services for metrics: %w", err)
	}
	pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("list runner pods for metrics: %w", err)
	}
	live := make(map[string]bool, len(pods.Items))
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			live[pod.Labels["agentapi.proxy/session-id"]] = true
		}
	}
	counts := map[string]int{"idle": 0, "running": 0, "offline": 0}
	for i := range services.Items {
		service := &services.Items[i]
		if service.DeletionTimestamp != nil {
			continue
		}
		id := service.Labels["agentapi.proxy/session-id"]
		switch {
		case !live[id]:
			counts["offline"]++
		case service.Labels["agentapi.proxy/stock"] == "true":
			counts["idle"]++
		default:
			counts["running"]++
		}
	}
	return counts, nil
}

// DeleteRunnerSessionsNotRegistered removes local runner workloads whose
// durable registration no longer exists on the parent. A runner is registered
// before its Service is created, so a newly-created workload cannot be removed
// by this reconciliation window.
func (m *KubernetesSessionManager) DeleteRunnerSessionsNotRegistered(ctx context.Context, registered map[string]struct{}) error {
	selector := m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session,agentapi.proxy/session-pool")
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("failed to list runner services for orphan cleanup: %w", err)
	}
	var cleanupErrs []string
	for i := range svcs.Items {
		id := svcs.Items[i].Labels["agentapi.proxy/session-id"]
		if id == "" {
			continue
		}
		if _, ok := registered[id]; ok {
			continue
		}
		retired, err := m.retireStockRunner(ctx, id)
		if err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Sprintf("retire %s: %v", id, err))
			continue
		}
		if !retired {
			continue
		}
		if err := m.deleteSession(ctx, id); err != nil {
			// An adopted runner can be left with only part of its Kubernetes
			// resources (for example, a Service after its Pod disappeared). Such a
			// workload is intentionally no longer registered by the parent, but it
			// cannot be restored into an in-memory session for DeleteSession. Delete
			// the conventionally named resources directly so the orphan does not
			// permanently consume pool capacity.
			if fallbackErr := m.deleteSessionResourcesByID(ctx, id); fallbackErr != nil {
				cleanupErrs = append(cleanupErrs, fmt.Sprintf("%s: %v (fallback: %v)", id, err, fallbackErr))
			}
		}
	}
	if len(cleanupErrs) > 0 {
		return fmt.Errorf("delete orphaned runner sessions: %s", strings.Join(cleanupErrs, "; "))
	}
	return nil
}

func (m *KubernetesSessionManager) deleteSessionResourcesByID(ctx context.Context, id string) error {
	prefix := "agentapi-session-" + id
	session := NewKubernetesSession(
		id, nil, prefix, prefix+"-svc", prefix+"-pvc", m.namespace,
		m.k8sConfig.BasePort, nil, nil,
	)
	return m.deleteSessionResources(ctx, session)
}

// PurgeStockSessions deletes all existing pre-warmed stock sessions (Service,
// Deployment, PVC). Called by the stock inventory worker on startup to ensure
// that stale pods built from an old image are replaced with fresh ones.
// This also purges sessions stuck in the "claiming" state (stock=claiming) that
// were abandoned mid-adoption due to a crash or restart.
func (m *KubernetesSessionManager) PurgeStockSessions(ctx context.Context) error {
	return m.purgeStockSessions(ctx, "")
}

// PurgeStockSessionsForPool retires and deletes idle stock belonging to pool.
// Allocation artifacts and the parent runner registry protect claimed runners.
func (m *KubernetesSessionManager) PurgeStockSessionsForPool(ctx context.Context, pool string) error {
	if strings.TrimSpace(pool) == "" {
		return fmt.Errorf("pool is required")
	}
	return m.purgeStockSessions(ctx, pool)
}

func (m *KubernetesSessionManager) purgeStockSessions(ctx context.Context, pool string) error {
	allocatedRunnerIDs, err := m.allocatedRunnerIDs(ctx)
	if err != nil {
		return fmt.Errorf("failed to resolve allocated runners for purge protection: %w", err)
	}
	// Use a set-based selector to match both stock=true (unclaimed) and
	// stock=claiming (abandoned mid-adoption). Collect session IDs from every
	// resource kind so a previous partial purge cannot leave orphaned stock
	// Deployments/PVCs behind.
	selector := "agentapi.proxy/stock in (true, claiming, creating),app.kubernetes.io/managed-by=agentapi-proxy"
	if pool != "" {
		selector += ",agentapi.proxy/session-pool=" + pool
	}
	selector = m.managerScopedSelector(selector)
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return fmt.Errorf("failed to list stock services for purge: %w", err)
	}
	allSessionSvcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session"),
	})
	if err != nil {
		return fmt.Errorf("failed to list session services for purge protection: %w", err)
	}
	deployments, err := m.client.AppsV1().Deployments(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return fmt.Errorf("failed to list stock deployments for purge: %w", err)
	}
	pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return fmt.Errorf("failed to list stock pods for purge: %w", err)
	}
	pvcs, err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return fmt.Errorf("failed to list stock pvcs for purge: %w", err)
	}
	settingsSecrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/resource=session-settings,agentapi.proxy/session-id",
	})
	if err != nil {
		return fmt.Errorf("failed to list session settings for purge protection: %w", err)
	}
	provisionRequests, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/provision-request=true,agentapi.proxy/session-id",
	})
	if err != nil {
		return fmt.Errorf("failed to list provision requests for purge protection: %w", err)
	}

	deletePolicy := metav1.DeletePropagationForeground
	deleteOptions := metav1.DeleteOptions{PropagationPolicy: &deletePolicy}

	var purgeErrs []string
	sessionIDs := make(map[string]struct{})
	allocatedSessionIDs := make(map[string]struct{})
	for _, sessionID := range allocatedRunnerIDs {
		if sessionID != "" {
			allocatedSessionIDs[sessionID] = struct{}{}
		}
	}
	for i := range allSessionSvcs.Items {
		svc := &allSessionSvcs.Items[i]
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID == "" || svc.DeletionTimestamp != nil {
			continue
		}
		stockState := svc.Labels["agentapi.proxy/stock"]
		if stockState != "true" && stockState != "claiming" {
			allocatedSessionIDs[sessionID] = struct{}{}
		}
	}
	// An allocation creates durable session settings and a provision request
	// before it updates the stock Service labels. Treat either Secret as proof
	// that the stock has been allocated. This closes the adoption window where
	// a manager restart could otherwise purge a running session whose Service is
	// still labeled stock=true or stock=claiming.
	for i := range settingsSecrets.Items {
		if sessionID := settingsSecrets.Items[i].Labels["agentapi.proxy/session-id"]; sessionID != "" {
			allocatedSessionIDs[sessionID] = struct{}{}
		}
	}
	for i := range provisionRequests.Items {
		if sessionID := provisionRequests.Items[i].Labels["agentapi.proxy/session-id"]; sessionID != "" {
			allocatedSessionIDs[sessionID] = struct{}{}
		}
	}
	for i := range svcs.Items {
		svc := &svcs.Items[i]
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID == "" {
			continue
		}
		if _, allocated := allocatedSessionIDs[sessionID]; allocated {
			log.Printf("[STOCK_INVENTORY] Skipping allocated session %s during stock purge (matched allocation artifact)", sessionID)
			continue
		}
		sessionIDs[sessionID] = struct{}{}

	}
	for i := range deployments.Items {
		if sessionID := deployments.Items[i].Labels["agentapi.proxy/session-id"]; sessionID != "" {
			if _, adopted := allocatedSessionIDs[sessionID]; adopted {
				log.Printf("[STOCK_INVENTORY] Skipping adopted session %s during stock purge (matched stale deployment label)", sessionID)
				continue
			}
			sessionIDs[sessionID] = struct{}{}
		}
	}
	for i := range pods.Items {
		if sessionID := pods.Items[i].Labels["agentapi.proxy/session-id"]; sessionID != "" {
			if _, adopted := allocatedSessionIDs[sessionID]; adopted {
				log.Printf("[STOCK_INVENTORY] Skipping adopted session %s during stock purge (matched stale pod label)", sessionID)
				continue
			}
			sessionIDs[sessionID] = struct{}{}
		}
	}
	for i := range pvcs.Items {
		if sessionID := pvcs.Items[i].Labels["agentapi.proxy/session-id"]; sessionID != "" {
			if _, adopted := allocatedSessionIDs[sessionID]; adopted {
				log.Printf("[STOCK_INVENTORY] Skipping adopted session %s during stock purge (matched stale pvc label)", sessionID)
				continue
			}
			sessionIDs[sessionID] = struct{}{}
		}
	}

	for sessionID := range sessionIDs {
		retired, err := m.retireStockRunner(ctx, sessionID)
		if err != nil {
			purgeErrs = append(purgeErrs, fmt.Sprintf("retire runner %s: %v", sessionID, err))
			continue
		}
		if !retired {
			continue
		}
		if err := m.client.CoreV1().Services(m.namespace).Delete(ctx, "agentapi-session-"+sessionID+"-svc", deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("service %s: %v", sessionID, err))
			continue
		}
		log.Printf("[STOCK_INVENTORY] Purging stock session %s", sessionID)

		// Delete workload. Try both workload kinds so stock sessions created
		// before a PVC setting change are also purged.
		workloadName := fmt.Sprintf("agentapi-session-%s", sessionID)
		if err := m.client.AppsV1().Deployments(m.namespace).Delete(ctx, workloadName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("deployment %s: %v", workloadName, err))
		}
		if err := m.client.CoreV1().Pods(m.namespace).Delete(ctx, workloadName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("pod %s: %v", workloadName, err))
		}

		// Delete PVC if present. This intentionally does not depend on the
		// current PVC setting because stale stock PVCs can remain after toggling
		// PVC support off.
		pvcName := fmt.Sprintf("agentapi-session-%s-pvc", sessionID)
		if err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Delete(ctx, pvcName, deleteOptions); err != nil && !errors.IsNotFound(err) {
			purgeErrs = append(purgeErrs, fmt.Sprintf("pvc %s: %v", pvcName, err))
		}
	}

	if len(purgeErrs) > 0 {
		return fmt.Errorf("purge errors: %s", strings.Join(purgeErrs, "; "))
	}
	log.Printf("[STOCK_INVENTORY] Purged %d stock session(s)", len(sessionIDs))
	return nil
}

type allocatedRunnerIDsKey struct{}

// WithAllocatedRunnerIDs shares the parent's allocation snapshot across one
// heartbeat reconciliation. An empty list is a valid snapshot.
func WithAllocatedRunnerIDs(ctx context.Context, ids []string) context.Context {
	return context.WithValue(ctx, allocatedRunnerIDsKey{}, ids)
}

func (m *KubernetesSessionManager) allocatedRunnerIDs(ctx context.Context) ([]string, error) {
	if ids, ok := ctx.Value(allocatedRunnerIDsKey{}).([]string); ok {
		return ids, nil
	}
	return m.fetchAllocatedRunnerIDs(ctx)
}

// ErrParentHeartbeatUnavailable indicates the parent returned HTTP 503.
var ErrParentHeartbeatUnavailable = fmt.Errorf("parent heartbeat returned HTTP 503")

// fetchAllocatedRunnerIDs asks the parent control plane which local runners
// have already accepted an allocation. Direct-runtime runners keep their local
// Kubernetes resources labeled as stock while serving a session, so the parent
// runner state is the durable authority that distinguishes them from idle stock.
func (m *KubernetesSessionManager) fetchAllocatedRunnerIDs(ctx context.Context) ([]string, error) {
	m.mutex.RLock()
	parentURL := m.runnerParentURL
	managerID := m.runnerManagerID
	managerToken := m.runnerManagerToken
	m.mutex.RUnlock()
	if parentURL == "" || managerID == "" || managerToken == "" {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, runnerParentRequestTimeout)
	defer cancel()
	endpoint := parentURL + "/internal/session-managers/" + url.PathEscape(managerID) + "/heartbeat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+managerToken)
	resp, err := instrumentedHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, ErrParentHeartbeatUnavailable
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("parent heartbeat returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		AllocatedRunnerIDs []string `json:"allocated_runner_ids"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode parent heartbeat: %w", err)
	}
	if result.AllocatedRunnerIDs == nil {
		return nil, fmt.Errorf("parent heartbeat omitted allocated runner IDs")
	}
	return result.AllocatedRunnerIDs, nil
}

// findStockSession lists Services labeled agentapi.proxy/stock=true and returns the
// oldest available one (by CreationTimestamp, ascending). Oldest sessions have been
// warmed up the longest and are the most ready to serve.
// Returns (nil, nil) when no stock is available.
// Note: Sandbox (network filter) is always enabled, so only DinD is queried.
func (m *KubernetesSessionManager) findStockSession(ctx context.Context, requirements coreallocation.Requirements) (*corev1.Service, error) {
	// Sandbox is always enabled (capability-sandbox=true)
	selector := fmt.Sprintf(
		"agentapi.proxy/stock=true,app.kubernetes.io/managed-by=agentapi-proxy,agentapi.proxy/capability-sandbox=true,agentapi.proxy/capability-dind=%t,!agentapi.proxy/session-pool",
		requirements.DinD,
	)
	selector = m.managerScopedSelector(selector)
	svcs, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to list stock services: %w", err)
	}

	// Sort by creation time ascending so the oldest (longest-warmed) session is preferred.
	sort.Slice(svcs.Items, func(i, j int) bool {
		return svcs.Items[i].CreationTimestamp.Before(&svcs.Items[j].CreationTimestamp)
	})

	for i := range svcs.Items {
		svc := &svcs.Items[i]
		if svc.DeletionTimestamp != nil {
			continue
		}
		if svc.Labels["agentapi.proxy/session-id"] == "" {
			continue
		}
		return svc, nil
	}
	return nil, nil
}

// claimStockService atomically claims a stock Service by transitioning the
// agentapi.proxy/stock label from "true" → "claiming" via an Update (which uses
// Kubernetes' resourceVersion-based optimistic locking).
// Using "claiming" instead of deleting the label ensures that ListSessions
// (which excludes any Service with the agentapi.proxy/stock key) never restores
// this Service with an empty user-id during the adoption window, preventing 403
// errors and ghost-session appearances on other proxy replicas.
// If another replica claims the same stock concurrently, the Update returns a
// Conflict error and the caller should fall back to creating a new session.
func (m *KubernetesSessionManager) claimStockService(ctx context.Context, svc *corev1.Service) (*corev1.Service, error) {
	if svc.Labels["agentapi.proxy/stock"] != "true" {
		return nil, fmt.Errorf("service %s is not a stock service", svc.Name)
	}
	// Transition to "claiming" so findStockSession (which filters stock=true) no
	// longer picks it up, while ListSessions (which requires !agentapi.proxy/stock)
	// also skips it until adoptStockSession removes the label entirely.
	svc.Labels["agentapi.proxy/stock"] = "claiming"
	// Update uses the ResourceVersion already set on svc for optimistic locking.
	updated, err := m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to claim stock service %s: %w", svc.Name, err)
	}
	return updated, nil
}

// adoptStockSession takes a claimed stock Service and turns it into a regular session.
// It updates Service/Deployment labels and annotations, builds the provision payload,
// and starts watchStockSession in the background.
func (m *KubernetesSessionManager) adoptStockSession(
	ctx context.Context,
	req *entities.RunServerRequest,
	webhookPayload []byte,
	stockSvc *corev1.Service,
) (entities.Session, error) {
	stockID := stockSvc.Labels["agentapi.proxy/session-id"]
	deploymentName := fmt.Sprintf("agentapi-session-%s", stockID)
	pvcName := fmt.Sprintf("agentapi-session-%s-pvc", stockID)

	sessionCtx, cancel := context.WithCancel(context.Background())

	// Build KubernetesSession reusing the stock's resource names.
	session := NewKubernetesSession(
		stockID,
		req,
		deploymentName,
		stockSvc.Name, // service name stays the same
		pvcName,
		m.namespace,
		m.k8sConfig.BasePort,
		cancel,
		webhookPayload,
	)

	// Cache initial message as description.
	if req.InitialMessage != "" {
		session.SetDescription(req.InitialMessage)
	}

	// Register proxy-wide status change broadcaster
	session.statusChangeCallback = m.broadcastStatusChange

	// Register session in memory.
	m.mutex.Lock()
	m.sessions[stockID] = session
	m.mutex.Unlock()

	log.Printf("[K8S_SESSION] Adopting stock session %s in namespace %s", stockID, m.namespace)

	effectiveSandbox := m.resolveSandboxParams(ctx, req)
	if err := m.applySandboxPolicyToProvisioner(ctx, stockID, stockSvc, effectiveSandbox); err != nil {
		if delErr := m.deleteSessionResources(ctx, session); delErr != nil {
			log.Printf("[K8S_SESSION] Failed to cleanup stock session after sandbox policy error: %v", delErr)
		}
		m.cleanupSession(stockID)
		cancel()
		return nil, fmt.Errorf("failed to apply sandbox policy to stock session: %w", err)
	}

	// Check whether the stock already has a PVC; if not, we leave it as EmptyDir.
	_, pvcErr := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Get(ctx, pvcName, metav1.GetOptions{})
	switch {
	case pvcErr == nil:
		log.Printf("[K8S_SESSION] Stock session %s has existing PVC %s, reusing it", stockID, pvcName)
		if currentPVC, err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Get(ctx, pvcName, metav1.GetOptions{}); err == nil {
			currentPVC.OwnerReferences = m.sessionServiceOwnerReferences(ctx, stockID)
			if _, err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Update(ctx, currentPVC, metav1.UpdateOptions{}); err != nil {
				log.Printf("[K8S_SESSION] Warning: failed to update stock PVC owner reference for session %s: %v", stockID, err)
			}
		}
	case errors.IsNotFound(pvcErr):
		log.Printf("[K8S_SESSION] Stock session %s has no PVC, using EmptyDir", stockID)
	default:
		log.Printf("[K8S_SESSION] Warning: failed to check PVC for stock session %s: %v", stockID, pvcErr)
	}

	// Ensure service account for team-scoped sessions (best-effort).
	if req.Scope == entities.ScopeTeam && req.TeamID != "" && m.serviceAccountEnsurer != nil {
		if err := m.serviceAccountEnsurer.EnsureServiceAccount(ctx, req.TeamID); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to ensure service account for team %s: %v", req.TeamID, err)
		}
	}

	// Build session settings and create a provision request for the adopted pod.
	// External allocations already carry fully-resolved settings, including the
	// direct parent runtime bootstrap, and must not be re-resolved locally.
	var sessionSettings *sessionsettings.SessionSettings
	if req.ProvisionSettings != nil {
		sessionSettings = m.normalizeProvisionSettings(req.ProvisionSettings)
	} else {
		sessionSettings = m.buildSessionSettings(ctx, session, req, webhookPayload)
	}
	if len(webhookPayload) > 0 {
		sessionSettings.WebhookPayload = string(webhookPayload)
	}
	session.SetProvisionSettings(sessionSettings)
	if err := m.createSessionSettingsSecretFromSettings(ctx, session, req, sessionSettings); err != nil {
		m.cleanupSession(stockID)
		cancel()
		return nil, fmt.Errorf("failed to create session settings secret for stock session: %w", err)
	}
	if err := m.CreateProvisionRequest(ctx, session); err != nil {
		m.cleanupSession(stockID)
		cancel()
		return nil, fmt.Errorf("failed to create provision request for stock session: %w", err)
	}

	// Update Service labels and annotations to reflect the new owner.
	now := time.Now()
	newLabels := m.buildLabels(session)
	annotations := map[string]string{
		"agentapi.proxy/created-at":      now.Format(time.RFC3339),
		"agentapi.proxy/updated-at":      now.Format(time.RFC3339),
		"agentapi.proxy/team-id":         req.TeamID,
		"agentapi.proxy/last-message-at": now.UTC().Format(time.RFC3339),
	}
	if req.AgentType != "" {
		annotations["agentapi.proxy/agent-type"] = req.AgentType
	}
	// Store initial message in annotation so all proxy replicas can read it immediately.
	if req.InitialMessage != "" {
		annotations["agentapi.proxy/initial-message"] = req.InitialMessage
	}
	if req.SessionTTL != "" {
		annotations["agentapi.proxy/session-ttl"] = req.SessionTTL
	}

	currentSvc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, stockSvc.Name, metav1.GetOptions{})
	if err != nil {
		m.cleanupSession(stockID)
		cancel()
		return nil, fmt.Errorf("failed to get stock service for label update: %w", err)
	}
	currentSvc.Labels = newLabels
	if currentSvc.Annotations == nil {
		currentSvc.Annotations = make(map[string]string)
	}
	for k, v := range annotations {
		currentSvc.Annotations[k] = v
	}
	if _, err := m.client.CoreV1().Services(m.namespace).Update(ctx, currentSvc, metav1.UpdateOptions{}); err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to update stock service labels for session %s: %v", stockID, err)
	}

	// Update workload metadata labels only to reflect the new owner.
	// For Deployments, do not update spec.template.labels because that would
	// trigger a rolling update while the provision request is being claimed.
	if m.isPVCEnabled() {
		currentDep, err := m.client.AppsV1().Deployments(m.namespace).Get(ctx, deploymentName, metav1.GetOptions{})
		if err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to get stock deployment for label update: %v", err)
		} else {
			currentDep.Labels = newLabels
			currentDep.OwnerReferences = m.sessionServiceOwnerReferences(ctx, stockID)
			if _, err := m.client.AppsV1().Deployments(m.namespace).Update(ctx, currentDep, metav1.UpdateOptions{}); err != nil {
				log.Printf("[K8S_SESSION] Warning: failed to update stock deployment labels for session %s: %v", stockID, err)
			}
		}
	} else {
		currentPod, err := m.client.CoreV1().Pods(m.namespace).Get(ctx, deploymentName, metav1.GetOptions{})
		if err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to get stock pod for label update: %v", err)
		} else {
			currentPod.Labels = newLabels
			currentPod.OwnerReferences = m.sessionServiceOwnerReferences(ctx, stockID)
			if _, err := m.client.CoreV1().Pods(m.namespace).Update(ctx, currentPod, metav1.UpdateOptions{}); err != nil {
				log.Printf("[K8S_SESSION] Warning: failed to update stock pod labels for session %s: %v", stockID, err)
			}
		}
	}

	// Start background watch. The Pod is already running and will claim the provision request.
	go m.watchStockSession(sessionCtx, session)

	// Log session start.
	repository := ""
	if req.RepoInfo != nil {
		repository = req.RepoInfo.FullName
	}
	if err := m.logger.LogSessionStart(stockID, repository); err != nil {
		log.Printf("[K8S_SESSION] Failed to log session start for stock session %s: %v", stockID, err)
	}

	// Invalidate session-list cache so the adopted stock session appears
	// immediately in every label-selector scoped list it belongs to.
	if m.sessionListCacheRepo != nil {
		if err := m.sessionListCacheRepo.InvalidateSessionListCache(context.Background(), m.namespace); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to invalidate session list cache after stock adopt: %v", err)
		}
	}

	log.Printf("[K8S_SESSION] Stock session %s adopted successfully", stockID)
	return session, nil
}

// watchStockSession monitors a stock-adopted session.
// Unlike watchSession, it skips the ReadyReplicas wait (Pod is already running)
// and waits for the pre-created Pod to claim its provision request.
func (m *KubernetesSessionManager) watchStockSession(ctx context.Context, session *KubernetesSession) {
	defer func() {
		log.Printf("[K8S_SESSION] Stock session %s watch ended", session.id)
	}()

	session.SetStatus("starting")

	// Wait for the pod to be ready before waiting on its provision request.
	// Although stock sessions are pre-warmed, the pod may not yet be ready if
	// the session was adopted immediately after creation (e.g. inventory was
	// just replenished). Reuse the same ready-wait loop used by watchSession.
	timeout := time.After(time.Duration(m.k8sConfig.PodStartTimeout) * time.Second)
	readyTicker := time.NewTicker(2 * time.Second)
	podReady := false
	for !podReady {
		select {
		case <-ctx.Done():
			readyTicker.Stop()
			log.Printf("[K8S_SESSION] Stock session %s context cancelled while waiting for pod", session.id)
			return
		case <-timeout:
			readyTicker.Stop()
			log.Printf("[K8S_SESSION] Stock session %s startup timeout", session.id)
			session.SetStatusMessage("Timed out waiting for the session workload to become ready")
			session.SetStatus("timeout")
			return
		case <-readyTicker.C:
			ready, err := m.isSessionWorkloadReady(context.Background(), session)
			if err == nil && ready {
				podReady = true
			}
		}
	}
	readyTicker.Stop()
	log.Printf("[K8S_SESSION] Stock session %s: Pod is ready", session.id)

	log.Printf("[K8S_SESSION] Waiting for pull provision request to become ready for stock session %s", session.id)
	if !m.waitForPullProvisioner(ctx, session) {
		return
	}
	if err := m.ScheduleSessionSuspend(ctx, session.ID()); err != nil {
		log.Printf("[K8S_SESSION] Failed to schedule initial suspend for stock session %s: %v", session.id, err)
	}

	// Continue watching deployment health. Runtime status is pushed outbound.
	m.runDeploymentStatusWatcher(ctx, session)
}

// GetSession returns a session by ID
// If the session is not in memory, it attempts to restore from Kubernetes Service
func (m *KubernetesSessionManager) GetSession(id string) entities.Session {
	return m.GetSessionWithContext(context.Background(), id)
}

// GetSessionWithContext bounds session restoration by the caller's deadline.
func (m *KubernetesSessionManager) GetSessionWithContext(ctx context.Context, id string) entities.Session {
	// First, check memory
	m.mutex.RLock()
	session, exists := m.sessions[id]
	m.mutex.RUnlock()

	// Try to restore from Kubernetes Service to check for stale adoption metadata
	// even when the session is in memory. A session cached while it was a stock pod
	// has an empty user-id and agent type; both are required after adoption. In
	// particular, suspension uses the agent type to decide whether an ACP checkpoint
	// must be written before deleting the workload.
	if exists && session.UserID() != "" && session.Request() != nil && session.Request().AgentType != "" {
		m.reconcileProvisionRequestStatus(ctx, session)
		return session
	}

	// Try to restore from Kubernetes Service
	serviceName := fmt.Sprintf("agentapi-session-%s-svc", id)
	svc, err := m.client.CoreV1().Services(m.namespace).Get(
		ctx, serviceName, metav1.GetOptions{})
	if err != nil {
		if !errors.IsNotFound(err) {
			log.Printf("[K8S_SESSION] Failed to get service %s: %v", serviceName, err)
		}
		// If we can't reach K8s but have the session in memory, still return it
		if exists {
			return session
		}
		return nil
	}

	// Don't restore if Service is being deleted
	if svc.DeletionTimestamp != nil {
		if exists {
			return session
		}
		return nil
	}

	// Repair adoption metadata from the canonical Service instead of doing a full
	// re-restore, which would start duplicate watcher goroutines.
	if exists {
		if session.UserID() == "" {
			if svcUserID := svc.Labels["agentapi.proxy/user-id"]; svcUserID != "" {
				log.Printf("[K8S_SESSION] GetSession: repairing stale user-id for session %s (was empty, now %s)", id, svcUserID)
				session.SetUserID(svcUserID)
			}
		}
		if session.Request() == nil {
			session.SetRequest(&entities.RunServerRequest{})
		}
		if session.Request().AgentType == "" {
			if agentType := restoreAgentTypeFromService(svc); agentType != "" {
				log.Printf("[K8S_SESSION] GetSession: repairing stale agent type for session %s (was empty, now %s)", id, agentType)
				session.Request().AgentType = agentType
			}
		}
		m.reconcileProvisionRequestStatus(ctx, session)
		return session
	}

	// Restore session from Service
	restored := m.restoreSessionFromService(ctx, svc)
	if restored == nil {
		return nil
	}
	m.reconcileProvisionRequestStatus(ctx, restored)

	// Phase 2: overlay agentapi runtime status from Redis if available.
	// The Kubernetes Deployment can only tell us "active" or "unhealthy".
	// Redis may have a more precise runtime status (running/error/timeout).
	if m.statusEventRepo != nil {
		runtimeStatusOverrideFromRedisWithContext(ctx, m.statusEventRepo, restored)
	}

	return restored
}

// UpdateSessionTags persists routing tags on the Service used as the canonical
// legacy Kubernetes session inventory. This keeps Slack attachments durable
// across API process restarts.
func (m *KubernetesSessionManager) UpdateSessionTags(ctx context.Context, id string, tags map[string]string) error {
	serviceName := fmt.Sprintf("agentapi-session-%s-svc", id)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if svc.Labels == nil {
			svc.Labels = make(map[string]string)
		}
		for key, value := range tags {
			svc.Labels["agentapi.proxy/tag-"+sanitizeLabelKey(key)] = sanitizeLabelValue(value)
		}
		_, err = m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{})
		return err
	}); err != nil {
		return fmt.Errorf("update session %s tags: %w", id, err)
	}
	m.mutex.RLock()
	session := m.sessions[id]
	m.mutex.RUnlock()
	if session != nil {
		session.MergeTags(tags)
	}
	m.invalidateSessionListCache("session tag update")
	return nil
}

// reconcileProvisionRequestStatus projects a committed provision result onto
// this replica's in-memory session. External Session Managers do not share the
// Redis status repository, so another replica may have accepted the report.
// The provision request Secret is the durable cross-replica source of truth.
func (m *KubernetesSessionManager) reconcileProvisionRequestStatus(ctx context.Context, session *KubernetesSession) {
	request, err := m.getProvisionRequest(ctx, session.ID())
	if err != nil {
		return
	}
	session.applyProvisionRequestStatus(request)
}

// EnsureSessionWorkload lazily recreates a missing Pod/Deployment while the
// canonical Service, settings Secret, snapshot, and (when enabled) PVC remain.
// It is invoked by authenticated GET traffic to the session chat routes.
func (m *KubernetesSessionManager) EnsureSessionWorkload(ctx context.Context, id string) (entities.Session, bool, error) {
	return m.ensureSessionWorkload(ctx, id, true)
}

func (m *KubernetesSessionManager) CheckRunningSessionWorkload(ctx context.Context, id string) error {
	_, _, err := m.ensureSessionWorkload(ctx, id, false)
	return err
}

func (m *KubernetesSessionManager) ensureSessionWorkload(ctx context.Context, id string, allowResume bool) (entities.Session, bool, error) {
	session := m.GetSession(id)
	if session == nil {
		return nil, false, fmt.Errorf("session %s not found", id)
	}
	ks, ok := session.(*KubernetesSession)
	if !ok {
		return session, false, nil
	}
	svc, serviceErr := m.client.CoreV1().Services(m.namespace).Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	if serviceErr == nil && svc.Annotations[restartHoldAnnotation] == "true" && ctx.Value(restartContextKey{}) != true {
		return session, false, fmt.Errorf("session is manually paused or restarting")
	}
	if err := serviceErr; err != nil {
		if errors.IsNotFound(err) {
			return nil, false, fmt.Errorf("canonical service for session %s not found", id)
		}
		return session, false, fmt.Errorf("get canonical service: %w", err)
	}
	if identity := ks.workloadIdentity; identity != nil {
		meta := m.getSessionMetaFromSecret(ctx, ks.ServiceName())
		if meta == nil {
			return session, false, coreRunner.ErrUnauthorized
		}
		revision, err := m.AuthorizeWorkloadIdentity(coreRunner.WorkloadIdentitySubject{
			Profile: identity.Profile, Scope: coreRunner.SubjectType(meta.Scope), UserID: meta.UserID, TeamID: meta.TeamID,
			ResourceTeamID: meta.WorkloadIdentityTeamID,
		})
		if err != nil || revision != identity.Revision {
			return session, false, coreRunner.ErrUnauthorized
		}
	}
	readyEndpoint, err := m.sessionHasReadyEndpoint(ctx, ks.ServiceName())
	if err != nil {
		return session, false, err
	}
	if session.Status() == "suspended" {
		// EndpointSlice/Endpoints updates can lag behind workload deletion. The
		// persisted suspended state is authoritative during that window.
		readyEndpoint = false
	}

	suspended := svc.Annotations[sessionSuspendedAtAnnotation] != ""
	if !allowResume {
		if suspended || !readyEndpoint {
			return session, false, fmt.Errorf("session workload is not running")
		}
		return session, false, nil
	}
	if m.isPVCEnabled() {
		deployment, err := m.client.AppsV1().Deployments(m.namespace).Get(ctx, ks.DeploymentName(), metav1.GetOptions{})
		switch {
		case err == nil:
			if readyEndpoint {
				return session, false, nil
			}
			if !suspended {
				ks.SetStatus("starting")
				m.startWorkloadStatusWatchers(context.Background(), ks)
				return session, true, nil
			}
			if err := m.deleteSuspendedDeploymentAndWait(ctx, deployment); err != nil {
				return session, false, err
			}
		case !errors.IsNotFound(err):
			return session, false, fmt.Errorf("get deployment: %w", err)
		}
		if err := m.requireSessionSettingsSecret(ctx, ks); err != nil {
			return session, false, err
		}
		if err := m.preparePersistentWorkloadResume(ctx, ks); err != nil {
			return session, false, err
		}
		if err := m.clearSessionSuspendState(ctx, ks.ServiceName()); err != nil {
			return session, false, err
		}
		if err := m.createDeployment(ctx, ks, ks.Request()); err != nil && !errors.IsAlreadyExists(err) {
			return session, false, fmt.Errorf("recreate deployment: %w", err)
		}
	} else {
		pod, err := m.client.CoreV1().Pods(m.namespace).Get(ctx, ks.DeploymentName(), metav1.GetOptions{})
		switch {
		case err == nil:
			if readyEndpoint {
				return session, false, nil
			}
			if !suspended {
				ks.SetStatus("starting")
				m.startWorkloadStatusWatchers(context.Background(), ks)
				return session, true, nil
			}
			if err := m.deleteSuspendedPodAndWait(ctx, pod); err != nil {
				return session, false, err
			}
		case !errors.IsNotFound(err):
			return session, false, fmt.Errorf("get pod: %w", err)
		}
		if err := m.requireSessionSettingsSecret(ctx, ks); err != nil {
			return session, false, err
		}
		if err := m.preparePersistentWorkloadResume(ctx, ks); err != nil {
			return session, false, err
		}
		if err := m.clearSessionSuspendState(ctx, ks.ServiceName()); err != nil {
			return session, false, err
		}
		if err := m.createPod(ctx, ks, ks.Request()); err != nil && !errors.IsAlreadyExists(err) {
			return session, false, fmt.Errorf("recreate pod: %w", err)
		}
	}

	ks.SetStatus("starting")
	log.Printf("[K8S_SESSION] Lazily recreated workload for session %s after chat access", id)
	m.startWorkloadStatusWatchers(context.Background(), ks)
	go m.scheduleSuspendWhenRestoredWorkloadReady(ks)
	return session, true, nil
}

func (m *KubernetesSessionManager) deleteSuspendedDeploymentAndWait(ctx context.Context, deployment *appsv1.Deployment) error {
	uid := deployment.UID
	err := m.client.AppsV1().Deployments(m.namespace).Delete(ctx, deployment.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if err != nil && !errors.IsNotFound(err) && !errors.IsConflict(err) {
		return fmt.Errorf("delete suspended deployment: %w", err)
	}
	if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, suspendedWorkloadDeletionTimeout, true, func(ctx context.Context) (bool, error) {
		current, getErr := m.client.AppsV1().Deployments(m.namespace).Get(ctx, deployment.Name, metav1.GetOptions{})
		if errors.IsNotFound(getErr) {
			return true, nil
		}
		if getErr != nil {
			return false, getErr
		}
		return current.UID != uid, nil
	}); err != nil {
		return fmt.Errorf("wait for suspended deployment deletion: %w", err)
	}
	return nil
}

func (m *KubernetesSessionManager) deleteSuspendedPodAndWait(ctx context.Context, pod *corev1.Pod) error {
	uid := pod.UID
	err := m.client.CoreV1().Pods(m.namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if err != nil && !errors.IsNotFound(err) && !errors.IsConflict(err) {
		return fmt.Errorf("delete suspended pod: %w", err)
	}
	if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, suspendedWorkloadDeletionTimeout, true, func(ctx context.Context) (bool, error) {
		current, getErr := m.client.CoreV1().Pods(m.namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if errors.IsNotFound(getErr) {
			return true, nil
		}
		if getErr != nil {
			return false, getErr
		}
		return current.UID != uid, nil
	}); err != nil {
		return fmt.Errorf("wait for suspended pod deletion: %w", err)
	}
	return nil
}

// preparePersistentWorkloadResume makes a recreated persistent workload fail
// closed if its saved ACP conversation cannot be loaded. Initial workloads have
// no ResumeFrom value and may create a new conversation; once the workload has
// been removed, the stable proxy session ID becomes the required snapshot key.
func (m *KubernetesSessionManager) preparePersistentWorkloadResume(ctx context.Context, session *KubernetesSession) error {
	if ctx.Value(parentResumeContextKey{}) == true {
		return nil
	}
	settings, err := m.CurrentSessionSettings(ctx, session.ID())
	if err != nil {
		return fmt.Errorf("load persistent resume settings: %w", err)
	}
	if m.config.SessionPersistence.Backend == "" {
		return nil
	}
	if strings.TrimSpace(settings.Session.ResumeFrom) != "" {
		return nil
	}
	// The manager-local session ID is the allocation ID. Persisted ACP state is
	// keyed by the stable public session ID carried in the provision settings so
	// it remains available when a replacement allocation is created.
	settings.Session.ResumeFrom = settings.Session.ID
	if err := m.PrepareSessionResume(ctx, session.ID(), settings); err != nil {
		return fmt.Errorf("persist required session resume: %w", err)
	}
	return nil
}

func (m *KubernetesSessionManager) PrepareSessionResume(ctx context.Context, id string, settings *sessionsettings.SessionSettings) error {
	session, ok := m.GetSession(id).(*KubernetesSession)
	if !ok || session == nil {
		return fmt.Errorf("session %s not found", id)
	}
	settings = m.normalizeProvisionSettings(settings)
	name := strings.TrimSuffix(session.ServiceName(), "-svc") + "-settings"
	existing, getErr := m.client.CoreV1().Secrets(m.namespace).Get(ctx, name, metav1.GetOptions{})
	if getErr != nil && !errors.IsNotFound(getErr) {
		return fmt.Errorf("get restart settings secret %s: %w", name, getErr)
	}
	req := &entities.RunServerRequest{UserID: settings.Session.UserID, Scope: entities.ResourceScope(settings.Session.Scope), TeamID: settings.Session.TeamID, AgentType: settings.Session.AgentType, Teams: settings.Session.Teams, InitialMessage: settings.InitialMessage, ProvisionSettings: settings}
	for _, storage := range settings.Storages {
		resolved := entities.ResolvedStorageAttachment{
			StorageAttachment: entities.StorageAttachment{StorageID: storage.StorageID, StoragePath: storage.StoragePath, MountPath: storage.MountPath, ReadOnly: storage.ReadOnly, Managed: storage.Managed},
			Kind:              entities.StorageKind(storage.Kind), Revision: storage.Revision,
		}
		for _, file := range storage.Files {
			resolved.Files = append(resolved.Files, entities.StorageFile{Path: file.Path, Digest: file.Digest, Size: file.Size, Mode: file.Mode, Revision: file.Revision})
		}
		req.Storages = append(req.Storages, resolved)
	}
	if settings.Sandbox != nil {
		req.Sandbox = &entities.SandboxParams{Enabled: settings.Sandbox.Enabled, PolicyID: settings.Sandbox.PolicyID, PolicyVersion: settings.Sandbox.PolicyVersion, AllowedDomains: settings.Sandbox.AllowedDomains, DeniedDomains: settings.Sandbox.DeniedDomains, CountMode: settings.Sandbox.CountMode}
	}
	if settings.Docker != nil {
		req.Docker = &entities.DockerParams{Enabled: settings.Docker.Enabled}
		for _, r := range settings.Docker.Registries {
			req.Docker.Registries = append(req.Docker.Registries, entities.DockerRegistry{Server: r.Server, Username: r.Username, Password: r.Password, SecretName: r.SecretName, Insecure: r.Insecure})
		}
	}

	if settings.Repository != nil {
		req.RepoInfo = &entities.RepositoryInfo{FullName: settings.Repository.FullName, CloneDir: settings.Repository.CloneDir, Branch: settings.Repository.Branch, PR: settings.Repository.PR}
	}
	session.SetRequest(req)
	session.SetProvisionSettings(settings)
	if settings.Session.AutoSuspendEnabled != nil {
		enabled := strconv.FormatBool(*settings.Session.AutoSuspendEnabled)
		seconds := strconv.FormatInt(int64(time.Duration(settings.Session.AutoSuspendMinutes)*time.Minute/time.Second), 10)
		patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":%q,"%s":%q,"%s":"resume"}}}`, sessionAutoSuspendEnabledAnnotation, enabled, sessionAutoSuspendIdleSecondsAnnotation, seconds, sessionAutoSuspendPolicySourceAnnotation))
		if _, err := m.client.CoreV1().Services(m.namespace).Patch(ctx, session.ServiceName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("persist resume auto-suspend policy: %w", err)
		}
	}
	if getErr == nil {
		yamlData, err := marshalMountedSessionSettings(settings)
		if err != nil {
			return fmt.Errorf("marshal restart settings: %w", err)
		}
		if existing.Data == nil {
			existing.Data = map[string][]byte{}
		}
		existing.Data["settings.yaml"] = yamlData
		_, err = m.client.CoreV1().Secrets(m.namespace).Update(ctx, existing, metav1.UpdateOptions{})
		return err
	}
	return m.createSessionSettingsSecretFromSettings(ctx, session, req, settings)
}

// normalizeProvisionSettings applies execution-plane capabilities to settings
// resolved by the parent API. Keep the parent's public session ID as the stable
// snapshot key so state survives allocation to a different local runner.
func (m *KubernetesSessionManager) normalizeProvisionSettings(settings *sessionsettings.SessionSettings) *sessionsettings.SessionSettings {
	if settings == nil {
		return nil
	}
	normalized := *settings
	normalized.Env = cloneStringMap(settings.Env)
	if normalized.Env == nil {
		normalized.Env = make(map[string]string)
	}
	normalized.Env[proxybinary.EnvName] = m.sessionBinaryPath()
	normalized.Session = settings.Session
	normalized.Session.PersistenceEnabled = m.config.SessionPersistence.Backend != ""
	normalized.ParentRuntime = m.executionPlaneParentRuntime(settings.ParentRuntime)
	m.mutex.RLock()
	parentURL := m.runnerParentURL
	m.mutex.RUnlock()
	sessionsettings.RouteEnvToParent(normalized.Env, parentURL)
	return &normalized
}

func (m *KubernetesSessionManager) executionPlaneParentRuntime(runtime *sessionsettings.ParentRuntimeConfig) *sessionsettings.ParentRuntimeConfig {
	m.mutex.RLock()
	parentURL := m.runnerParentURL
	m.mutex.RUnlock()
	if runtime == nil || parentURL == "" {
		return runtime
	}
	next := *runtime
	next.Endpoint = parentURL
	return &next
}

func (m *KubernetesSessionManager) scheduleSuspendWhenRestoredWorkloadReady(session *KubernetesSession) {
	timeout := time.Duration(m.k8sConfig.PodStartTimeout) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		ready, err := m.isSessionWorkloadReady(ctx, session)
		if err == nil && ready {
			if err := m.ScheduleSessionSuspend(ctx, session.ID()); err != nil {
				log.Printf("[K8S_SESSION] Failed to schedule post-resume suspend for session %s: %v", session.ID(), err)
			}
			return
		}
		select {
		case <-ctx.Done():
			log.Printf("[K8S_SESSION] Timed out waiting to schedule post-resume suspend for session %s", session.ID())
			return
		case <-ticker.C:
		}
	}
}

func (m *KubernetesSessionManager) clearSessionSuspendState(ctx context.Context, serviceName string) error {
	patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{"%s":null,"%s":null}}}`, sessionSuspendAtAnnotation, sessionSuspendedAtAnnotation))
	if _, err := m.client.CoreV1().Services(m.namespace).Patch(ctx, serviceName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("clear suspend state: %w", err)
	}
	return nil
}

func (m *KubernetesSessionManager) requireSessionSettingsSecret(ctx context.Context, session *KubernetesSession) error {
	name := strings.TrimSuffix(session.ServiceName(), "-svc") + "-settings"
	if _, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, name, metav1.GetOptions{}); err != nil {
		return fmt.Errorf("get restart settings secret %s: %w", name, err)
	}
	return nil
}

func (m *KubernetesSessionManager) sessionHasReadyEndpoint(ctx context.Context, serviceName string) (bool, error) {
	endpoints, err := m.client.CoreV1().Endpoints(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get session endpoints: %w", err)
	}
	for _, subset := range endpoints.Subsets {
		if len(subset.Addresses) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// runtimeStatusOverrideFromRedis reads the latest agentapi runtime status from
// Redis and, when it is more informative than the current in-memory status,
// applies it to the session via SetStatusSilent so no additional broadcast is
// triggered (the broadcasting pod already did that).
//
// Kubernetes terminal/health statuses remain authoritative. A restored
// "starting" status may, however, come from a lagging workload snapshot. In
// that case a newer runtime event is the better source of truth.
func runtimeStatusOverrideFromRedis(repo portrepos.StatusEventRepository, session entities.Session) {
	runtimeStatusOverrideFromRedisWithContext(context.Background(), repo, session)
}

func runtimeStatusOverrideFromRedisWithContext(ctx context.Context, repo portrepos.StatusEventRepository, session entities.Session) {
	ks, ok := session.(*KubernetesSession)
	if !ok {
		return
	}
	currentStatus := ks.Status()
	if currentStatus != "active" && currentStatus != "running" && currentStatus != "starting" {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	redisStatus, updatedAt, err := repo.GetStatus(ctx, ks.ID())
	if err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to read Redis status for session=%s: %v", ks.ID(), err)
		return
	}
	if redisStatus == "" {
		return // No Redis entry; keep Kubernetes-derived status.
	}
	if currentStatus == "starting" && !updatedAt.After(ks.UpdatedAt()) {
		return // The workload transition is newer; do not mask a real restart.
	}

	// Only replace with more-specific runtime statuses.
	switch redisStatus {
	case "running", "active", "error", "timeout":
		if redisStatus != currentStatus {
			log.Printf("[K8S_SESSION] Overlaying Redis runtime status session=%s %s→%s",
				ks.ID(), currentStatus, redisStatus)
		}
		ks.SetStatusSilentAt(redisStatus, updatedAt)
	}
}

// ListSessions returns all sessions matching the filter.
// Sessions are read from label-filtered Kubernetes informer stores. The
// initial LIST establishes each store, then WATCH events keep it current.
func (m *KubernetesSessionManager) ListSessions(filter entities.SessionFilter) []entities.Session {
	labelSelector := m.buildLabelSelector(filter)
	ctx := context.Background()
	allSessions := m.fetchSessionsFromK8s(ctx, labelSelector, filter)
	m.hydrateSessionStatusMessages(ctx, allSessions)
	allocationSessions := m.fetchSessionAllocationsFromK8s(ctx, filter)

	return mergeSessionAllocations(m.applySessionListFilters(allSessions, filter), allocationSessions)
}

func (m *KubernetesSessionManager) hydrateSessionStatusMessages(ctx context.Context, sessions []entities.Session) {
	for _, session := range sessions {
		ks, ok := session.(*KubernetesSession)
		if !ok || (ks.Status() != "error" && ks.Status() != "timeout") || ks.StatusMessage() != "" {
			continue
		}
		request, err := m.getProvisionRequest(ctx, ks.ID())
		if err != nil || request.Message == "" {
			continue
		}
		ks.SetStatusMessage(request.Message)
		ks.SetErrorCode(request.ErrorCode)
	}
}

func mergeSessionAllocations(sessions []entities.Session, allocationSessions []entities.Session) []entities.Session {
	if len(allocationSessions) == 0 {
		return sessions
	}
	seen := make(map[string]struct{}, len(sessions))
	for _, session := range sessions {
		seen[session.ID()] = struct{}{}
	}
	for _, session := range allocationSessions {
		if _, ok := seen[session.ID()]; ok {
			continue
		}
		sessions = append(sessions, session)
	}
	return sessions
}

func (m *KubernetesSessionManager) invalidateSessionListCache(reason string) {
	if m.sessionListCacheRepo == nil {
		return
	}
	if err := m.sessionListCacheRepo.InvalidateSessionListCache(context.Background(), m.namespace); err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to invalidate session list cache after %s: %v", reason, err)
	}
}

func (m *KubernetesSessionManager) fetchSessionAllocationsFromK8s(ctx context.Context, filter entities.SessionFilter) []entities.Session {
	secrets, err := m.listSessionAllocations(ctx, filter)
	if err != nil {
		log.Printf("[K8S_SESSION] Failed to list session allocations: %v", err)
		return nil
	}

	sessions := make([]entities.Session, 0, len(secrets.Items))
	for i := range secrets.Items {
		sec := &secrets.Items[i]
		if sec.DeletionTimestamp != nil {
			continue
		}
		data := sec.Data[sessionAllocationDataKey]
		if len(data) == 0 {
			continue
		}
		var allocation coreallocation.AllocationRequest
		if err := json.Unmarshal(data, &allocation); err != nil {
			log.Printf("[K8S_SESSION] Failed to decode session allocation %s: %v", sec.Name, err)
			continue
		}
		if allocation.SessionID == "" || allocation.Request == nil {
			continue
		}
		scope := allocation.Request.Scope
		if scope == "" {
			scope = entities.ScopeUser
		}
		session := entities.NewProxySessionWithStatus(
			allocation.SessionID,
			allocation.Request.UserID,
			scope,
			allocation.Request.TeamID,
			allocation.Request.Tags,
			allocation.UpdatedAt,
			string(allocation.Status),
		)
		session.SetStatusMessage(allocation.Message)
		if len(m.applySessionListFilters([]entities.Session{session}, filter)) == 0 {
			continue
		}
		sessions = append(sessions, session)
	}
	return sessions
}

const sessionAllocationListCacheTTL = 2 * time.Second

func (m *KubernetesSessionManager) listSessionAllocations(ctx context.Context, filter entities.SessionFilter) (*corev1.SecretList, error) {
	if err := m.ensureSessionInformers(ctx); err == nil {
		items := m.filteredAllocationInformerItems(filter)
		secrets := &corev1.SecretList{Items: make([]corev1.Secret, 0, len(items))}
		for _, item := range items {
			secret, ok := item.(*corev1.Secret)
			if ok {
				secrets.Items = append(secrets.Items, *secret.DeepCopy())
			}
		}
		return secrets, nil
	}

	// Startup fallback: retain availability if the informer cannot complete its
	// initial sync. Once synced, all subsequent reads use the local store.
	if secrets, ok := m.cachedSessionAllocations(); ok {
		return secrets, nil
	}
	value, err, _ := m.allocationListLoad.Do("active", func() (interface{}, error) {
		if secrets, ok := m.cachedSessionAllocations(); ok {
			return secrets, nil
		}
		selector := "agentapi.proxy/session-allocation=true,agentapi.proxy/session-allocation-status in (pending,allocating,error)"
		if filter.UserID != "" {
			selector += ",agentapi.proxy/user-id=" + sanitizeLabelValue(filter.UserID)
		}
		if filter.Scope == entities.ScopeTeam {
			selector += ",agentapi.proxy/scope=team"
		}
		if filter.TeamID != "" {
			selector += ",agentapi.proxy/team-id-hash=" + hashTeamID(filter.TeamID)
		}
		for key, value := range filter.Tags {
			selector += ",agentapi.proxy/tag-" + sanitizeLabelKey(key) + "=" + sanitizeLabelValue(value)
		}
		secrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
			LabelSelector: selector,
		})
		if err != nil {
			return nil, err
		}
		m.allocationListMu.Lock()
		m.allocationListCache = secrets.DeepCopy()
		m.allocationListUntil = time.Now().Add(sessionAllocationListCacheTTL)
		m.allocationListMu.Unlock()
		return secrets.DeepCopy(), nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*corev1.SecretList).DeepCopy(), nil
}

func (m *KubernetesSessionManager) filteredAllocationInformerItems(filter entities.SessionFilter) []interface{} {
	indexer := m.allocationInformer.GetIndexer()
	if filter.UserID != "" {
		if items, err := indexer.ByIndex(sessionUserInformerIndex, sanitizeLabelValue(filter.UserID)); err == nil {
			return items
		}
	}
	if filter.TeamID != "" {
		if items, err := indexer.ByIndex(sessionTeamInformerIndex, hashTeamID(filter.TeamID)); err == nil {
			return items
		}
	}
	if len(filter.TeamIDs) > 0 {
		items := make([]interface{}, 0)
		seen := make(map[string]struct{})
		for _, teamID := range filter.TeamIDs {
			matched, err := indexer.ByIndex(sessionTeamInformerIndex, hashTeamID(teamID))
			if err != nil {
				return m.allocationInformer.GetStore().List()
			}
			for _, item := range matched {
				accessor, err := meta.Accessor(item)
				if err != nil {
					continue
				}
				if _, ok := seen[accessor.GetName()]; ok {
					continue
				}
				seen[accessor.GetName()] = struct{}{}
				items = append(items, item)
			}
		}
		return items
	}
	if len(filter.Tags) > 0 {
		keys := make([]string, 0, len(filter.Tags))
		for key := range filter.Tags {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		indexKey := "agentapi.proxy/tag-" + sanitizeLabelKey(keys[0]) + "=" + sanitizeLabelValue(filter.Tags[keys[0]])
		if items, err := indexer.ByIndex(sessionTagInformerIndex, indexKey); err == nil {
			return items
		}
	}
	return m.allocationInformer.GetStore().List()
}

const sessionInformerSyncTimeout = 15 * time.Second

const (
	sessionIDInformerIndex   = "agentapi.session-id"
	sessionTagInformerIndex  = "agentapi.session-tag"
	sessionUserInformerIndex = "agentapi.user-id"
	sessionTeamInformerIndex = "agentapi.team-id-hash"
)

func sessionIDIndexFunc(obj interface{}) ([]string, error) {
	accessor, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	if id := accessor.GetLabels()["agentapi.proxy/session-id"]; id != "" {
		return []string{id}, nil
	}
	return nil, nil
}

func sessionTagIndexFunc(obj interface{}) ([]string, error) {
	accessor, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	var values []string
	for key, value := range accessor.GetLabels() {
		if strings.HasPrefix(key, "agentapi.proxy/tag-") {
			values = append(values, key+"="+value)
		}
	}
	return values, nil
}

func sessionLabelIndexFunc(label string) cache.IndexFunc {
	return func(obj interface{}) ([]string, error) {
		accessor, err := meta.Accessor(obj)
		if err != nil {
			return nil, err
		}
		if value := accessor.GetLabels()[label]; value != "" {
			return []string{value}, nil
		}
		return nil, nil
	}
}

func (m *KubernetesSessionManager) ensureSessionInformers(ctx context.Context) error {
	m.sessionInformerOnce.Do(func() {
		resourceFactory := informers.NewSharedInformerFactoryWithOptions(
			m.client,
			0,
			informers.WithNamespace(m.namespace),
			informers.WithTweakListOptions(func(options *metav1.ListOptions) {
				options.LabelSelector = "agentapi.proxy/session-id"
			}),
		)
		allocationFactory := informers.NewSharedInformerFactoryWithOptions(
			m.client,
			0,
			informers.WithNamespace(m.namespace),
			informers.WithTweakListOptions(func(options *metav1.ListOptions) {
				options.LabelSelector = "agentapi.proxy/session-allocation=true,agentapi.proxy/session-allocation-status in (pending,allocating,error)"
			}),
		)
		m.serviceInformer = resourceFactory.Core().V1().Services().Informer()
		if m.isPVCEnabled() {
			m.workloadInformer = resourceFactory.Apps().V1().Deployments().Informer()
		} else {
			m.workloadInformer = resourceFactory.Core().V1().Pods().Informer()
		}
		m.allocationInformer = allocationFactory.Core().V1().Secrets().Informer()
		for _, informer := range []cache.SharedIndexInformer{m.serviceInformer, m.workloadInformer} {
			if err := informer.AddIndexers(cache.Indexers{
				sessionIDInformerIndex:  sessionIDIndexFunc,
				sessionTagInformerIndex: sessionTagIndexFunc,
			}); err != nil {
				log.Printf("[K8S_SESSION] Failed to add session informer indexes: %v", err)
			}
		}
		if err := m.allocationInformer.AddIndexers(cache.Indexers{
			sessionUserInformerIndex: sessionLabelIndexFunc("agentapi.proxy/user-id"),
			sessionTeamInformerIndex: sessionLabelIndexFunc("agentapi.proxy/team-id-hash"),
			sessionTagInformerIndex:  sessionTagIndexFunc,
		}); err != nil {
			log.Printf("[K8S_SESSION] Failed to add session allocation informer indexes: %v", err)
		}
		resourceFactory.Start(m.sessionInformerCtx.Done())
		allocationFactory.Start(m.sessionInformerCtx.Done())
	})

	waitCtx, cancel := context.WithTimeout(ctx, sessionInformerSyncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(waitCtx.Done(), m.serviceInformer.HasSynced, m.workloadInformer.HasSynced, m.allocationInformer.HasSynced) {
		return fmt.Errorf("timed out waiting for Kubernetes session informer cache sync")
	}
	return nil
}

func (m *KubernetesSessionManager) cachedSessionAllocations() (*corev1.SecretList, bool) {
	m.allocationListMu.RLock()
	defer m.allocationListMu.RUnlock()
	if m.allocationListCache == nil || time.Now().After(m.allocationListUntil) {
		return nil, false
	}
	return m.allocationListCache.DeepCopy(), true
}

func (m *KubernetesSessionManager) invalidateSessionAllocationListCache() {
	m.allocationListMu.Lock()
	m.allocationListCache = nil
	m.allocationListUntil = time.Time{}
	m.allocationListMu.Unlock()
}

// redisSessionListCacheTTL is the TTL passed to the cache repository.
// Extended from 15s to 60s to reduce Kubernetes API calls while still ensuring
// reasonable freshness for session list queries.
const redisSessionListCacheTTL = 60 * time.Second

// fetchSessionsFromK8s reads the Kubernetes Service and workload informer
// stores and returns all sessions that match the label selector. A direct LIST
// is used only when the initial informer sync cannot complete.
// In-memory-only filters (status, teamIDs, tags) are NOT applied here so
// callers can reuse the broad informer snapshot across filter variants.
func (m *KubernetesSessionManager) fetchSessionsFromK8s(ctx context.Context, labelSelector string, filter entities.SessionFilter) []entities.Session {
	if err := m.ensureSessionInformers(ctx); err == nil {
		return m.fetchSessionsFromInformer(labelSelector, filter)
	} else {
		log.Printf("[K8S_SESSION] Session informer unavailable, falling back to Kubernetes LIST: %v", err)
	}
	return m.fetchSessionsDirect(ctx, labelSelector, filter)
}

func (m *KubernetesSessionManager) fetchSessionsFromInformer(labelSelector string, filter entities.SessionFilter) []entities.Session {
	selector, err := labels.Parse(labelSelector)
	if err != nil {
		log.Printf("[K8S_SESSION] Failed to parse session label selector %q: %v", labelSelector, err)
		return []entities.Session{}
	}

	serviceItems := m.serviceInformer.GetStore().List()
	// SlackBot reuse always supplies tags. Use the first tag's informer index so
	// lookup cost depends on matching sessions, not every session in the cluster.
	if len(filter.Tags) > 0 {
		keys := make([]string, 0, len(filter.Tags))
		for key := range filter.Tags {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		key := "agentapi.proxy/tag-" + sanitizeLabelKey(keys[0])
		indexed, indexErr := m.serviceInformer.GetIndexer().ByIndex(sessionTagInformerIndex, key+"="+sanitizeLabelValue(filter.Tags[keys[0]]))
		if indexErr == nil {
			serviceItems = indexed
		}
	}
	result := make([]entities.Session, 0)
	for _, item := range serviceItems {
		svc, ok := item.(*corev1.Service)
		if !ok || svc.DeletionTimestamp != nil || !selector.Matches(labels.Set(svc.Labels)) {
			continue
		}
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID == "" {
			continue
		}
		userID := svc.Labels["agentapi.proxy/user-id"]
		if filter.UserID != "" && userID != filter.UserID {
			continue
		}
		var deployment *appsv1.Deployment
		var pod *corev1.Pod
		workloads, _ := m.workloadInformer.GetIndexer().ByIndex(sessionIDInformerIndex, sessionID)
		for _, item := range workloads {
			switch workload := item.(type) {
			case *appsv1.Deployment:
				deployment = workload
			case *corev1.Pod:
				pod = workload
			}
		}
		session := m.getOrRestoreSessionWithWorkload(svc.DeepCopy(), deployment, pod)
		if session != nil {
			result = append(result, session)
		}
	}
	return result
}

func (m *KubernetesSessionManager) fetchSessionsDirect(ctx context.Context, labelSelector string, filter entities.SessionFilter) []entities.Session {
	services, err := m.client.CoreV1().Services(m.namespace).List(
		ctx,
		metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		log.Printf("[K8S_SESSION] Failed to list services: %v", err)
		return []entities.Session{}
	}

	deploymentMap := make(map[string]*appsv1.Deployment)
	podMap := make(map[string]*corev1.Pod)
	if m.isPVCEnabled() {
		// Batch fetch deployments once to avoid N+1 API calls.
		deployments, err := m.client.AppsV1().Deployments(m.namespace).List(
			ctx,
			metav1.ListOptions{LabelSelector: labelSelector})
		if err != nil {
			log.Printf("[K8S_SESSION] Failed to list deployments: %v", err)
			// Continue without workload info – sessions will have "stopped" status.
		}
		if deployments != nil {
			for i := range deployments.Items {
				dep := &deployments.Items[i]
				if sid := dep.Labels["agentapi.proxy/session-id"]; sid != "" {
					deploymentMap[sid] = dep
				}
			}
		}
	} else {
		pods, err := m.client.CoreV1().Pods(m.namespace).List(
			ctx,
			metav1.ListOptions{LabelSelector: labelSelector})
		if err != nil {
			log.Printf("[K8S_SESSION] Failed to list pods: %v", err)
		}
		if pods != nil {
			for i := range pods.Items {
				pod := &pods.Items[i]
				if sid := pod.Labels["agentapi.proxy/session-id"]; sid != "" {
					podMap[sid] = pod
				}
			}
		}
	}

	var result []entities.Session
	for i := range services.Items {
		svc := &services.Items[i]
		if svc.DeletionTimestamp != nil {
			continue
		}
		sessionID := svc.Labels["agentapi.proxy/session-id"]
		if sessionID == "" {
			continue
		}
		userID := svc.Labels["agentapi.proxy/user-id"]
		if filter.UserID != "" && userID != filter.UserID {
			continue
		}
		session := m.getOrRestoreSessionWithWorkload(svc, deploymentMap[sessionID], podMap[sessionID])
		if session == nil {
			continue
		}
		result = append(result, session)
	}
	return result
}

// applySessionListFilters applies the in-memory-only parts of filter to
// sessions and returns the matching subset.
func (m *KubernetesSessionManager) applySessionListFilters(sessions []entities.Session, filter entities.SessionFilter) []entities.Session {
	var result []entities.Session
	for _, session := range sessions {
		if filter.Status != "" && session.Status() != filter.Status {
			continue
		}
		if filter.Scope != "" && session.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && session.TeamID() != filter.TeamID {
			continue
		}
		if len(filter.TeamIDs) > 0 && session.Scope() == entities.ScopeTeam {
			teamMatch := false
			for _, tid := range filter.TeamIDs {
				if session.TeamID() == tid {
					teamMatch = true
					break
				}
			}
			if !teamMatch {
				continue
			}
		}
		if len(filter.Tags) > 0 {
			matchAll := true
			sessionTags := session.Tags()
			for k, v := range filter.Tags {
				sv, exists := sessionTags[k]
				if !exists || sanitizeLabelValue(sv) != sanitizeLabelValue(v) {
					matchAll = false
					break
				}
			}
			if !matchAll {
				continue
			}
		}
		result = append(result, session)
	}
	return result
}

// sessionsToCacheDTOs converts a slice of entities.Session to cache DTOs.
// Only fields present on the entities.Session interface are available here;
// extra KubernetesSession fields (deploymentName, serviceName) are captured
// via a type assertion when possible.
func sessionsToCacheDTOs(sessions []entities.Session) []portrepos.CachedSessionDTO {
	dtos := make([]portrepos.CachedSessionDTO, 0, len(sessions))
	for _, s := range sessions {
		dto := portrepos.CachedSessionDTO{
			ID:            s.ID(),
			UserID:        s.UserID(),
			Scope:         string(s.Scope()),
			TeamID:        s.TeamID(),
			Tags:          s.Tags(),
			Status:        s.Status(),
			StartedAt:     s.StartedAt(),
			UpdatedAt:     s.UpdatedAt(),
			LastMessageAt: s.LastMessageAt(),
			Description:   s.Description(),
			Annotations:   sessionAnnotations(s),
		}
		if provider, ok := s.(interface{ StatusMessage() string }); ok {
			dto.StatusMessage = provider.StatusMessage()
		}
		// Capture Kubernetes-specific fields when available.
		if ks, ok := s.(*KubernetesSession); ok {
			dto.ServicePort = ks.servicePort
			dto.Namespace = ks.namespace
			dto.DeploymentName = ks.deploymentName
			dto.ServiceName = ks.serviceName
			if ks.request != nil {
				dto.InitialMessage = ks.request.InitialMessage
			}
			dto.IsStock = ks.isStock
		}
		dtos = append(dtos, dto)
	}
	return dtos
}

type sessionAnnotationsProvider interface {
	Annotations() entities.SessionAnnotations
}

func sessionAnnotations(s entities.Session) entities.SessionAnnotations {
	if annotated, ok := s.(sessionAnnotationsProvider); ok {
		return annotated.Annotations()
	}
	return entities.SessionAnnotations{}
}

// getOrRestoreSessionWithWorkload gets a session from memory or restores it from Service
// using a pre-fetched workload to avoid additional API calls.
func (m *KubernetesSessionManager) getOrRestoreSessionWithWorkload(svc *corev1.Service, deployment *appsv1.Deployment, pod *corev1.Pod) *KubernetesSession {
	// Don't restore if Service is being deleted (same guard as GetSession)
	if svc.DeletionTimestamp != nil {
		return nil
	}

	sessionID := svc.Labels["agentapi.proxy/session-id"]

	// Check if session exists in memory
	m.mutex.RLock()
	session, exists := m.sessions[sessionID]
	m.mutex.RUnlock()

	if exists {
		session.SetAnnotations(sessionAnnotationsFromMap(svc.Annotations))
		// If the in-memory session was cached when this Service was still a stock
		// session (user-id was empty at restore time), and the Service now has a
		// real owner, repair the user-id in-place so authorization checks pass.
		// This avoids the need for a proxy restart to recover from the race where
		// another replica restored the session before stock adoption completed.
		if session.UserID() == "" {
			if svcUserID := svc.Labels["agentapi.proxy/user-id"]; svcUserID != "" {
				log.Printf("[K8S_SESSION] Repairing stale user-id for session %s (was empty, now %s)", sessionID, svcUserID)
				session.SetUserID(svcUserID)
			}
		}
		return session
	}

	// Restore session from Service with pre-fetched workload
	restored := m.restoreSessionFromServiceWithWorkload(svc, deployment, pod)
	if restored != nil && m.statusEventRepo != nil {
		runtimeStatusOverrideFromRedis(m.statusEventRepo, restored)
	}
	return restored
}

// DeleteSession stops and removes a session
// If the session is not in memory, it attempts to restore from Kubernetes Service first
func (m *KubernetesSessionManager) DeleteSession(id string) error {
	return m.deleteSession(context.Background(), id)
}

func (m *KubernetesSessionManager) deleteSession(ctx context.Context, id string) error {
	// First, check memory
	m.mutex.RLock()
	session, exists := m.sessions[id]
	m.mutex.RUnlock()

	// If not in memory, try to get from GetSession (which will restore from Service)
	if !exists {
		if restored := m.GetSessionWithContext(ctx, id); restored != nil {
			m.mutex.RLock()
			session, exists = m.sessions[id]
			m.mutex.RUnlock()
		}
	}

	if !exists || session == nil {
		return fmt.Errorf("session not found: %s", id)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	log.Printf("[K8S_SESSION] Deleting session %s", id)
	session.SetStatus(entities.SessionStatusTerminating)

	// Invoke registered handlers BEFORE cancelling the context or removing Kubernetes resources.
	// At this point the session's Service endpoint is still reachable (e.g. for GetMessages).
	m.handlersMutex.RLock()
	handlers := make([]SessionDeletedHandler, len(m.onSessionDeletedHandlers))
	copy(handlers, m.onSessionDeletedHandlers)
	m.handlersMutex.RUnlock()

	if len(handlers) > 0 {
		handlerCtx, handlerCancel := context.WithTimeout(ctx, 60*time.Second)
		defer handlerCancel()
		for _, h := range handlers {
			h(handlerCtx, session)
		}
	}

	// Cancel context to trigger cleanup
	if session != nil {
		session.Cancel()
	}

	// Delete Kubernetes resources
	deleteCtx, cancel := context.WithTimeout(ctx, time.Duration(m.k8sConfig.PodStopTimeout)*time.Second)
	defer cancel()

	if err := m.deleteSessionResources(deleteCtx, session); err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to delete session resources: %v", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// Publish the successful terminal state before removing the session and its
	// Redis status. SSE consumers can then distinguish deletion from an agent
	// endpoint failure while the list entry is being removed.
	session.SetStatus(entities.SessionStatusTerminated)

	// Remove session from map
	m.cleanupSession(id)

	// Clean up Redis status key.
	if m.statusEventRepo != nil {
		delCtx, delCancel := context.WithTimeout(ctx, 3*time.Second)
		defer delCancel()
		if err := m.statusEventRepo.DeleteStatus(delCtx, id); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to delete Redis status for session=%s: %v", id, err)
		}
	}

	// Remove the deleted session from cache instead of invalidating all entries.
	// This is more efficient and preserves cache hits for other sessions.
	if m.sessionListCacheRepo != nil {
		invCtx, invCancel := context.WithTimeout(ctx, 3*time.Second)
		defer invCancel()
		if err := m.sessionListCacheRepo.DeleteSessionFromCache(invCtx, m.namespace, id, redisSessionListCacheTTL); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to delete session from cache: %v", err)
		}
	}

	// Log session end
	if err := m.logger.LogSessionEnd(id, 0); err != nil {
		log.Printf("[K8S_SESSION] Failed to log session end: %v", err)
	}

	log.Printf("[K8S_SESSION] Session %s deleted successfully", id)
	return nil
}

// Shutdown gracefully stops all sessions
// Note: This does NOT delete Kubernetes resources (Deployment, Service, PVC, Secret).
// Resources are preserved so sessions can be restored when the proxy restarts.
// Use DeleteSession to explicitly delete a session and its resources.
func (m *KubernetesSessionManager) Shutdown(timeout time.Duration) error {
	if m.sessionInformerStop != nil {
		m.sessionInformerStop()
	}
	if m.suspendCancel != nil {
		m.suspendCancel()
	}
	m.mutex.Lock()
	sessionCount := len(m.sessions)
	// Clear in-memory sessions (resources remain in Kubernetes)
	m.sessions = make(map[string]*KubernetesSession)
	m.mutex.Unlock()

	log.Printf("[K8S_SESSION] Shutting down, preserving %d session(s) in Kubernetes for recovery", sessionCount)
	return nil
}

// SendMessage sends a message to an existing session.
// For ACP sessions (claude-acp, codex-acp, pi, cursor, antigravity) it uses the ACP JSON-RPC 2.0
// POST /rpc endpoint with session/prompt; for standard agentapi sessions it
// uses the agentapi-compatible POST /message endpoint.
func (m *KubernetesSessionManager) SendMessage(ctx context.Context, id string, message string) error {
	if ks, ok := m.GetSession(id).(*KubernetesSession); ok && ks != nil {
		svc, err := telemetry.Operation(ctx, "sessionmanager.SendMessage.GetService", func(operationCtx context.Context) (*corev1.Service, error) {
			return m.client.CoreV1().Services(m.namespace).Get(operationCtx, ks.ServiceName(), metav1.GetOptions{})
		}, telemetry.String("session.id", id), telemetry.String("k8s.service.name", ks.ServiceName()))
		if err != nil {
			return err
		}
		if svc.Annotations[restartHoldAnnotation] == "true" {
			return fmt.Errorf("session is paused or restarting")
		}
	}

	session := m.GetSession(id)
	if session == nil {
		return fmt.Errorf("session not found: %s", id)
	}

	status := session.Status()
	if status != "active" && status != "starting" && status != "running" {
		return fmt.Errorf("session is not active: status=%s", status)
	}
	store := m.connectedSessionControlStore(ctx, id)
	if store == nil {
		return fmt.Errorf("session outbound control connection is unavailable")
	}
	telemetry.SetAttributes(ctx, telemetry.String("session.message_transport", "control_store"))
	payload, err := json.Marshal(map[string]string{"content": message})
	if err != nil {
		return fmt.Errorf("marshal session control prompt: %w", err)
	}
	_, err = telemetry.Operation(ctx, "sessionmanager.SendMessage.EnqueueControlPrompt", func(operationCtx context.Context) (string, error) {
		return store.EnqueueCommand(operationCtx, id, coresessioncontrol.Command{ID: uuid.NewString(), Type: "prompt", Payload: payload, CreatedAt: time.Now().UTC()})
	}, telemetry.String("session.id", id))
	if err != nil {
		return fmt.Errorf("enqueue session control prompt: %w", err)
	}
	// A queued prompt is durable work even before the in-session control client
	// polls it. Reflect that immediately so trigger-based reuse does not continue
	// to look idle (`active`) while the follow-up turn is pending.
	if ks, ok := session.(*KubernetesSession); ok {
		ks.SetStatus(entities.SessionStatusRunning)
	}
	return nil
}

// StopAgent queues a cancellation for the session's outbound control client.
func (m *KubernetesSessionManager) StopAgent(ctx context.Context, id string) error {
	// Get session
	session := m.GetSession(id)
	if session == nil {
		return fmt.Errorf("session not found: %s", id)
	}

	// Check session status
	status := session.Status()
	if status != "active" && status != "starting" && status != "running" {
		return fmt.Errorf("session is not active: status=%s", status)
	}
	store := m.connectedSessionControlStore(ctx, id)
	if store == nil {
		return fmt.Errorf("session outbound control connection is unavailable")
	}
	_, err := store.EnqueueCommand(ctx, id, coresessioncontrol.Command{ID: uuid.NewString(), Type: "cancel", CreatedAt: time.Now().UTC()})
	if err != nil {
		return fmt.Errorf("enqueue session control cancel: %w", err)
	}
	return nil
}

func (m *KubernetesSessionManager) getSessionControlStore() coresessioncontrol.Store {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	return m.sessionControlStore
}

func (m *KubernetesSessionManager) connectedSessionControlStore(ctx context.Context, sessionID string) coresessioncontrol.Store {
	store := m.getSessionControlStore()
	if store == nil {
		return nil
	}
	connectionCtx, cancel := context.WithTimeout(ctx, sessionControlConnectionTimeout)
	defer cancel()
	connected, err := telemetry.Operation(connectionCtx, "sessionmanager.CheckControlConnection", func(operationCtx context.Context) (bool, error) {
		connected, err := store.IsConnected(operationCtx, sessionID)
		telemetry.SetAttributes(operationCtx, telemetry.Bool("session.control_connected", connected))
		return connected, err
	}, telemetry.String("session.id", sessionID))
	if err != nil {
		log.Printf("[SESSION_CONTROL] Failed to check outbound connection for session %s: %v", sessionID, err)
		return nil
	}
	if !connected {
		return nil
	}
	return store
}

func isACPAgentType(agentType string) bool {
	return agentType == "claude-acp" || agentType == "codex-acp" || agentType == "pi" || agentType == "cursor" || agentType == "antigravity"
}

func supportedAgentTypeOrDefault(agentType string) string {
	switch agentType {
	case "claude-acp", "codex-acp", "pi", "cursor", "antigravity":
		return agentType
	default:
		return ""
	}
}

func credentialOwnersForRequest(req *entities.RunServerRequest) []string {
	owners := make([]string, 0, 2)
	switch req.CredentialSource {
	case "session_user":
		owners = append(owners, req.UserID)
	case "triggered_user", "github_sender":
		if req.TriggeredUserID != "" {
			owners = append(owners, req.TriggeredUserID)
		}
		if req.Scope == entities.ScopeTeam && req.TeamID != "" {
			owners = append(owners, req.TeamID)
		}
	case "team":
		teamID := req.TeamID
		if teamID == "" {
			teamID = req.SettingsTeamID
		}
		owners = append(owners, teamID)
	case "none":
	case "":
		if req.SettingsTeamID != "" {
			owners = append(owners, req.SettingsTeamID)
		} else if req.Scope == entities.ScopeUser || req.Scope == "" {
			owners = append(owners, req.UserID)
		}
	}
	return owners
}

// resolveAutoAgentType selects Codex only when the credentials that will be
// mounted into the session contain ~/.codex/auth.json. All other cases use Claude.
func (m *KubernetesSessionManager) resolveAutoAgentType(ctx context.Context, req *entities.RunServerRequest) string {
	if req.AgentType == "" {
		req.AgentType = m.defaultAgentTypeForRequest(ctx, req)
	}
	if req.AgentType != "auto" {
		return req.AgentType
	}
	if req.CodexConnection.Compatible() {
		return "codex-acp"
	}
	for _, owner := range credentialOwnersForRequest(req) {
		if owner == "" {
			continue
		}
		files, _ := m.loadCredentialFiles(ctx, owner)
		if len(files) == 0 {
			continue
		}
		for _, file := range files {
			if file.Path == sessionsettings.ManagedFileTypes[sessionsettings.FileTypeCodexAuth] {
				log.Printf("[K8S_SESSION] Resolved auto agent type to codex-acp for credential owner %s", owner)
				return "codex-acp"
			}
		}
		// buildSessionSettings mounts the first owner's valid file set only, so a
		// later fallback owner's Codex credentials would not be available.
		break
	}
	log.Printf("[K8S_SESSION] Resolved auto agent type to claude-acp (Codex auth.json not found)")
	return "claude-acp"
}

func (m *KubernetesSessionManager) defaultAgentTypeForRequest(ctx context.Context, req *entities.RunServerRequest) string {
	settingsName := ""
	if req.SettingsTeamID != "" {
		settingsName = req.SettingsTeamID
	} else if req.Scope == entities.ScopeTeam {
		settingsName = req.TeamID
	} else {
		settingsName = req.UserID
	}
	if settingsName != "" && m.settingsRepo != nil {
		settings, err := m.settingsRepo.FindByName(settingsaccess.Launch(ctx, settingsName), settingsName)
		if err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to read default agent type for %s: %v", settingsName, err)
		} else if agentType := settings.DefaultAgentType(); agentType != "" {
			return agentType
		}
	}
	return "auto"
}

func restoreAgentTypeFromService(svc *corev1.Service) string {
	if svc == nil {
		return ""
	}
	if agentType := svc.Annotations["agentapi.proxy/agent-type"]; agentType != "" {
		return agentType
	}
	return svc.Labels["agentapi.proxy/agent-type"]
}

// GetMessages retrieves conversation history from a session
func (m *KubernetesSessionManager) GetMessages(ctx context.Context, id string) ([]portrepos.Message, error) {
	return telemetry.Operation(ctx, "services.KubernetesSessionManager.GetMessages", func(ctx context.Context) ([]portrepos.Message, error) {
		return m.getMessages(ctx, id)
	})
}

func (m *KubernetesSessionManager) getMessages(ctx context.Context, id string) ([]portrepos.Message, error) {
	if m.GetSession(id) == nil {
		return nil, fmt.Errorf("session not found: %s", id)
	}
	return nil, fmt.Errorf("session history is available only through the outbound runtime connection")
}

// createPVC creates a PersistentVolumeClaim for the session
func (m *KubernetesSessionManager) createPVC(ctx context.Context, session *KubernetesSession) error {
	storageSize := resource.MustParse(m.k8sConfig.PVCStorageSize)

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            session.PVCName(),
			Namespace:       m.namespace,
			Labels:          m.buildLabels(session),
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, session.id),
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{
				corev1.ReadWriteOnce,
			},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: storageSize,
				},
			},
		},
	}

	// Set storage class if specified
	if m.k8sConfig.PVCStorageClass != "" {
		pvc.Spec.StorageClassName = &m.k8sConfig.PVCStorageClass
	}

	_, err := m.client.CoreV1().PersistentVolumeClaims(m.namespace).Create(ctx, pvc, metav1.CreateOptions{})
	return err
}

// createSessionWorkload creates the Kubernetes workload for the session.
// PVC-backed sessions keep using a Deployment so they can recover from pod
// restarts. Sessions without a PVC are intentionally ephemeral and run as a
// single Pod with restartPolicy=Never.
func (m *KubernetesSessionManager) createSessionWorkload(ctx context.Context, session *KubernetesSession, req *entities.RunServerRequest) error {
	if m.isPVCEnabled() {
		return m.createDeployment(ctx, session, req)
	}
	return m.createPod(ctx, session, req)
}

// createDeployment creates a Deployment for the session
func (m *KubernetesSessionManager) createDeployment(ctx context.Context, session *KubernetesSession, req *entities.RunServerRequest) error {
	deployment, err := m.buildDeployment(ctx, session, req)
	if err != nil {
		return err
	}
	if err := m.prepareDink(ctx, session, deployment); err != nil {
		return err
	}
	_, err = m.client.AppsV1().Deployments(m.namespace).Create(ctx, deployment, metav1.CreateOptions{})
	return err
}

// createPod creates a standalone Pod for an ephemeral session.
func (m *KubernetesSessionManager) createPod(ctx context.Context, session *KubernetesSession, req *entities.RunServerRequest) error {
	deployment, err := m.buildDeployment(ctx, session, req)
	if err != nil {
		return err
	}
	if err := m.prepareDink(ctx, session, deployment); err != nil {
		return err
	}
	podTemplate := deployment.Spec.Template
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            session.DeploymentName(),
			Namespace:       m.namespace,
			Labels:          podTemplate.Labels,
			Annotations:     podTemplate.Annotations,
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, session.id),
		},
		Spec: podTemplate.Spec,
	}
	pod.Spec.RestartPolicy = corev1.RestartPolicyNever

	_, err = m.client.CoreV1().Pods(m.namespace).Create(ctx, pod, metav1.CreateOptions{})
	return err
}

const sessionCLIPath = "/opt/ccplant/bin/ccplant"
const defaultExecutorSocketPath = "/run/ccplant-executor/executor.sock"
const defaultHerdrRuntimePath = "/run/ccplant-herdr"

func (m *KubernetesSessionManager) sessionBinaryPath() string {
	if m.k8sConfig.CLIImage != "" {
		return sessionCLIPath
	}
	return proxybinary.Resolve(m.config.BinaryPath)
}

// buildDeployment builds the Deployment object used directly for PVC-backed
// sessions and as a Pod template source for ephemeral sessions.
func (m *KubernetesSessionManager) buildDeployment(ctx context.Context, session *KubernetesSession, req *entities.RunServerRequest) (*appsv1.Deployment, error) {
	labels := m.buildLabels(session)
	envVars := m.buildEnvVars(session, req)
	if req.Environment["AGENTAPI_SESSION_RUNNER_TOKEN"] != "" {
		for i := range envVars {
			if envVars[i].Name == "AGENTAPI_SESSION_RUNNER_TOKEN" {
				envVars[i].Value = ""
				envVars[i].ValueFrom = &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: runnerCredentialSecretName(session.id)}, Key: "runner-token"}}
			}
		}
	}
	replicas := int32(1)

	resources := buildResourceRequirements(
		m.k8sConfig.CPURequest,
		m.k8sConfig.CPULimit,
		m.k8sConfig.MemoryRequest,
		m.k8sConfig.MemoryLimit,
	)

	// Build init containers and sandbox sidecar.
	// Sandbox (network filter) is now always enabled - it cannot be opted out.
	sandboxEnabled := true
	// Ensure req.Sandbox has a valid value with default settings
	if req.Sandbox == nil {
		req.Sandbox = &entities.SandboxParams{Enabled: true}
	} else {
		req.Sandbox.Enabled = true
	}
	var initContainers []corev1.Container
	var sandboxSidecar *corev1.Container
	var sandboxEnvVars []corev1.EnvVar
	effectiveSandbox := m.resolveSandboxParams(ctx, req)
	initContainers, sandboxSidecar, sandboxEnvVars = m.buildSandboxContainers(effectiveSandbox, deriveSessionControlToken(m.k8sConfig.ProvisionerToken, session.id))
	if m.isPVCEnabled() {
		// Persistent workspaces can outlive the runtime image and its user setup.
		// Older sessions may therefore contain files owned by root (notably Git
		// pack indexes created with mode 0400).  fsGroup is not sufficient for
		// those files on every CSI driver, so normalize the workspace before the
		// non-root provisioner tries to clone or restore repository state.
		rootUID := int64(0)
		falseVal := false
		command := []string{"chown", "-R", "999:999", "/home/agentapi/workdir"}
		if m.config.SessionPersistence.Backend == "volume" {
			command = []string{"/bin/sh", "-ec", "mkdir -p /home/agentapi/workdir/.agentapi/persistent-home/claude-projects /home/agentapi/workdir/.agentapi/persistent-home/codex /home/agentapi/workdir/.agentapi/persistent-home/pi-sessions /home/agentapi/workdir/.agentapi/persistent-home/herdr-core && chown -R 999:999 /home/agentapi/workdir"}
		}
		initContainers = append(initContainers, corev1.Container{
			Name:            "prepare-workdir-permissions",
			Image:           m.k8sConfig.Image,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			Command:         command,
			SecurityContext: &corev1.SecurityContext{
				RunAsUser:    &rootUID,
				RunAsNonRoot: &falseVal,
			},
			VolumeMounts: []corev1.VolumeMount{{
				Name:      "workdir",
				MountPath: "/home/agentapi/workdir",
			}},
		})
	}

	var sciaInitContainer *corev1.Container
	var sciaSidecar *corev1.Container
	if m.sciaSessionSidecarEnabled(req) {
		var sciaUserToken string
		if apiKey := m.ensurePersonalAPIKey(ctx, req.UserID); apiKey != nil {
			sciaUserToken = apiKey.APIKey()
		}
		var sciaEnvVars []corev1.EnvVar
		sciaInitContainer, sciaSidecar, sciaEnvVars = m.buildSciaSidecarContainers(req, sandboxEnabled, sciaUserToken)
		initContainers = append(initContainers, *sciaInitContainer)
		envVars = append(envVars, corev1.EnvVar{Name: "AGENTAPI_SCIA_SESSION_SIDECAR_ENABLED", Value: "true"})
		// Route external provisioner traffic through SCIA from startup. Internal
		// control-plane callbacks must bypass SCIA: proxying Kubernetes service
		// addresses can send them to the public API instead of session-manager.
		sandboxEnvVars = provisionerSciaEnvVars(sciaEnvVars)
	}

	// Build DinD sidecar if Docker-in-Docker is enabled.
	dindEnabled := req.Docker != nil && req.Docker.Enabled
	var dindSidecar *corev1.Container
	var dindEnvVars []corev1.EnvVar
	var dindVolumes []corev1.Volume
	if dindEnabled && m.k8sConfig.DinDMode != config.KubernetesSessionDinDModeDink {
		var dockerConfig *sessionsettings.DockerConfig
		if req.Docker != nil {
			registries := make([]sessionsettings.RegistryConfig, 0, len(req.Docker.Registries))
			for _, r := range req.Docker.Registries {
				registries = append(registries, sessionsettings.RegistryConfig{
					Server:     r.Server,
					Username:   r.Username,
					Password:   r.Password,
					SecretName: r.SecretName,
					Insecure:   r.Insecure,
				})
			}
			dockerConfig = &sessionsettings.DockerConfig{
				Enabled:    true,
				Registries: registries,
			}
		}
		dindSidecar, dindEnvVars, dindVolumes = m.buildDinDContainers(dockerConfig)
	}

	// Determine working directory
	// Always use /home/agentapi/workdir as base; clone-repo will create /home/agentapi/workdir/repo
	// Setting workingDir to repo path would cause Kubernetes to pre-create the dir as root
	workingDir := "/home/agentapi/workdir"

	// Build envFrom for GitHub secrets
	// Two secrets are used:
	// - GitHubSecretName: Contains GITHUB_TOKEN, GITHUB_APP_PEM, GITHUB_APP_ID, GITHUB_INSTALLATION_ID (authentication)
	// - GitHubConfigSecretName: Contains GITHUB_API, GITHUB_URL (configuration for Enterprise Server)
	var envFrom []corev1.EnvFromSource

	// params.github_token overrides shared authentication, but the Enterprise
	// Server URL configuration is independent and must always be mounted when set.
	if req.GithubToken == "" && m.k8sConfig.GitHubSecretName != "" {
		envFrom = append(envFrom, corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: m.k8sConfig.GitHubSecretName,
				},
				Optional: boolPtr(true),
			},
		})
	}

	if m.k8sConfig.GitHubConfigSecretName != "" {
		envFrom = append(envFrom, corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: m.k8sConfig.GitHubConfigSecretName,
				},
				Optional: boolPtr(true),
			},
		})
		log.Printf("[K8S_SESSION] Mounting GitHub config Secret %s for session %s", m.k8sConfig.GitHubConfigSecretName, session.id)
	}

	// Build container spec.
	// The container runs agent-provisioner, which serves local health/status
	// endpoints and pulls provision requests from the proxy internal API.
	container := corev1.Container{
		Name:            "agentapi",
		Image:           m.k8sConfig.Image,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		WorkingDir:      workingDir,
		Env:             append(append(envVars, sandboxEnvVars...), dindEnvVars...),
		EnvFrom:         envFrom,
		Resources:       resources,
		VolumeMounts:    m.buildMainContainerVolumeMounts(session, req),
		// Kubernetes command overrides the image ENTRYPOINT, so invoke tini here
		// explicitly. It remains PID 1 and reaps orphaned agent/tool processes.
		Command: []string{"/usr/bin/tini"},
		Args: []string{
			"-g", "--", "/bin/sh", "-c",
			"exec " + proxybinary.ShellReference() + " agent-provisioner --socket " + provisionerSocketPath + " --lifecycle-host 0.0.0.0 --lifecycle-port 9001",
		},
		// Liveness only verifies that the provisioner is serving. Readiness stays
		// false until startup prefetch completes so runners cannot be claimed early.
		LivenessProbe: &corev1.Probe{
			ProbeHandler:        localUnixHTTPProbe("/livez", provisionerSocketPath),
			InitialDelaySeconds: 5,
			PeriodSeconds:       5,
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:        localUnixHTTPProbe("/healthz", provisionerSocketPath),
			InitialDelaySeconds: 2,
			PeriodSeconds:       2,
		},
	}
	container.Env = append(container.Env, corev1.EnvVar{Name: "AGENTAPI_BIND_HOST", Value: "127.0.0.1"})
	container.Env = append(container.Env,
		corev1.EnvVar{Name: "AGENTAPI_LOCAL_SOCKET", Value: agentSocketPath},
		corev1.EnvVar{Name: "PROVISIONER_LOCAL_SOCKET", Value: provisionerSocketPath},
	)
	var moliSidecar *corev1.Container
	if m.k8sConfig.MoliEnabled {
		moliSidecar = m.buildMoliSidecar()
		endpoint := fmt.Sprintf("http://127.0.0.1:%d", m.k8sConfig.MoliPort)
		container.Env = append(container.Env,
			corev1.EnvVar{Name: "MOLI_CDP_ENDPOINT", Value: endpoint},
			corev1.EnvVar{Name: "CDP_ENDPOINT", Value: endpoint},
		)
	}
	executorEnabled := m.k8sConfig.ExecutorEnabled && m.k8sConfig.CLIImage != ""
	if executorEnabled {
		container.Env = append(container.Env,
			corev1.EnvVar{Name: "CCPLANT_EXECUTOR_REQUIRED", Value: "1"},
			corev1.EnvVar{Name: "CCPLANT_EXECUTOR_SOCKET", Value: defaultExecutorSocketPath},
			// Shell commands run in the executor sidecar. Share herdr-core's
			// Unix socket so hc launched there reaches the session's core instead
			// of starting an isolated core inside the sidecar.
			corev1.EnvVar{Name: "XDG_RUNTIME_DIR", Value: defaultHerdrRuntimePath},
		)
		container.VolumeMounts = append(container.VolumeMounts,
			corev1.VolumeMount{Name: "executor-socket", MountPath: filepath.Dir(defaultExecutorSocketPath)},
			corev1.VolumeMount{Name: "herdr-runtime", MountPath: defaultHerdrRuntimePath},
			corev1.VolumeMount{Name: "agent-local-sockets", MountPath: filepath.Dir(provisionerSocketPath)},
		)
	}

	// Build volumes
	volumes := m.buildVolumes(session)
	if sandboxEnabled {
		volumes = append(volumes,
			corev1.Volume{Name: "sandbox-iptables", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: "nfa-runtime", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		)
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: "nfa-runtime", MountPath: "/run/nfa"})
		if sandboxSidecar != nil {
			sandboxSidecar.VolumeMounts = append(sandboxSidecar.VolumeMounts, corev1.VolumeMount{Name: "nfa-runtime", MountPath: "/run/nfa"})
		}
	}
	if m.sciaSessionSidecarEnabled(req) {
		volumes = append(volumes,
			corev1.Volume{
				Name: "scia-config",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
			corev1.Volume{
				Name: "scia-mitm-ca",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		)
	}
	if dindEnabled {
		volumes = append(volumes, dindVolumes...)
	}
	if moliSidecar != nil {
		volumes = append(volumes, corev1.Volume{Name: "moli-tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	}

	// Copy the release-specific CLI into a writable volume as the Pod user.
	// Agent assets and their image tag remain independent of application releases.
	// Mount the destination outside /opt/ccplant/bin in the init container: the
	// compatibility image's /usr/local/bin/ccplant symlink points there, and
	// mounting an empty volume over it would hide the binary we need to copy.
	if m.k8sConfig.CLIImage != "" {
		volumes = append(volumes, corev1.Volume{
			Name:         "ccplant-cli",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		initContainers = append(initContainers, corev1.Container{
			Name:            "install-ccplant-cli",
			Image:           m.k8sConfig.CLIImage,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			Command:         []string{"/bin/sh", "-ec", "cp -f /usr/local/bin/ccplant /ccplant-cli/ccplant && chmod 0555 /ccplant-cli/ccplant"},
			VolumeMounts:    []corev1.VolumeMount{{Name: "ccplant-cli", MountPath: "/ccplant-cli"}},
		})
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
			Name: "ccplant-cli", MountPath: "/opt/ccplant/bin", ReadOnly: true,
		})
		if executorEnabled {
			container.VolumeMounts = append(container.VolumeMounts,
				corev1.VolumeMount{Name: "ccplant-cli", MountPath: "/bin/bash", SubPath: "ccplant", ReadOnly: true},
				corev1.VolumeMount{Name: "ccplant-cli", MountPath: "/usr/bin/bash", SubPath: "ccplant", ReadOnly: true},
			)
		}
	}
	if executorEnabled {
		volumes = append(volumes,
			corev1.Volume{Name: "executor-socket", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: "executor-private-home", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: "herdr-runtime", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: "agent-local-sockets", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		)
		rootUID := int64(0)
		falseVal := false
		initContainers = append(initContainers, corev1.Container{
			Name:            "prepare-agent-local-sockets",
			Image:           m.k8sConfig.Image,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			Command:         []string{"/bin/sh", "-ec", "chown 999:999 /tmp/ccplant && chmod 0700 /tmp/ccplant"},
			SecurityContext: &corev1.SecurityContext{RunAsUser: &rootUID, RunAsNonRoot: &falseVal},
			VolumeMounts: []corev1.VolumeMount{{
				Name: "agent-local-sockets", MountPath: filepath.Dir(provisionerSocketPath),
			}},
		})
		initContainers = append(initContainers, corev1.Container{
			Name:            "prepare-executor-private-home",
			Image:           m.k8sConfig.Image,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			Command: []string{"/bin/sh", "-ec",
				"mkdir -p /executor-home/codex /executor-home/claude /executor-home/docker /executor-home/gcloud /executor-home/ccplant && : > /executor-home/claude.json && chown -R 999:999 /executor-home && chmod 000 /executor-home/claude.json"},
			SecurityContext: &corev1.SecurityContext{RunAsUser: &rootUID, RunAsNonRoot: &falseVal},
			VolumeMounts: []corev1.VolumeMount{{
				Name: "executor-private-home", MountPath: "/executor-home",
			}},
		})
		// The executor only mounts the repository subdirectory, so make sure the
		// subPath exists before kubelet starts the native sidecar.  Keeping the
		// rest of workdir out of the executor prevents it from reaching persisted
		// agent state under .agentapi/persistent-home.
		initContainers = append(initContainers, corev1.Container{
			Name:            "prepare-executor-workspace",
			Image:           m.k8sConfig.Image,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			Command:         []string{"/bin/sh", "-ec", "mkdir -p /home/agentapi/workdir/repo && chown 999:999 /home/agentapi/workdir/repo"},
			SecurityContext: &corev1.SecurityContext{RunAsUser: &rootUID, RunAsNonRoot: &falseVal},
			VolumeMounts: []corev1.VolumeMount{{
				Name: "workdir", MountPath: "/home/agentapi/workdir",
			}},
		})
	}

	// Run the executor as a native sidecar so kubelet restarts it independently
	// after failures such as OOM kills, even for ephemeral Pods whose Pod-level
	// restart policy remains Never.
	if executorEnabled {
		executorMounts := m.buildExecutorVolumeMounts()
		executorMounts = append(executorMounts,
			corev1.VolumeMount{Name: "executor-socket", MountPath: filepath.Dir(defaultExecutorSocketPath)},
			corev1.VolumeMount{Name: "herdr-runtime", MountPath: defaultHerdrRuntimePath},
			// The provisioner socket is the session-local authenticated CLI broker.
			// Callers present no credential; the provisioner applies the in-memory
			// session credential after enforcing the agent policy and session scope.
			corev1.VolumeMount{Name: "agent-local-sockets", MountPath: filepath.Dir(agentSocketPath)},
			corev1.VolumeMount{Name: "ccplant-cli", MountPath: "/opt/ccplant/bin", ReadOnly: true},
		)
		executorAuditEnv := corev1.EnvVar{Name: "CCPLANT_EXECUTOR_AUDIT_SOCKET", Value: provisionerSocketPath}
		if m.k8sConfig.ExecutorAuditDisabled {
			executorAuditEnv = corev1.EnvVar{Name: "CCPLANT_EXECUTOR_AUDIT_DISABLED", Value: "1"}
		}
		restartAlways := corev1.ContainerRestartPolicyAlways
		initContainers = append(initContainers, corev1.Container{
			Name: "executor", Image: m.k8sConfig.Image,
			ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
			WorkingDir:      workingDir,
			Command:         []string{"/usr/bin/tini"},
			Args:            []string{"-g", "--", sessionCLIPath, "executor-server", "--socket", defaultExecutorSocketPath},
			Env: []corev1.EnvVar{
				{Name: "XDG_RUNTIME_DIR", Value: defaultHerdrRuntimePath},
				{Name: "AGENTAPI_LOCAL_SOCKET", Value: agentSocketPath},
				executorAuditEnv,
			},
			VolumeMounts:  executorMounts,
			RestartPolicy: &restartAlways,
			Resources: buildResourceRequirements(
				defaultIfEmpty(m.k8sConfig.ExecutorCPURequest, "10m"),
				defaultIfEmpty(m.k8sConfig.ExecutorCPULimit, "2"),
				defaultIfEmpty(m.k8sConfig.ExecutorMemoryRequest, "512Mi"),
				defaultIfEmpty(m.k8sConfig.ExecutorMemoryLimit, "4Gi"),
			),
		})
	}

	// Build containers list.
	// Note: credentials-sync is now handled as a goroutine inside agent-provisioner
	// (pkg/provisioner/provision.go) after user context is established, so the
	// UserID is always set correctly even for stock pool pods.
	containers := []corev1.Container{container}
	if sandboxSidecar != nil {
		containers = append(containers, *sandboxSidecar)
	}
	if sciaSidecar != nil {
		containers = append(containers, *sciaSidecar)
	}
	if dindSidecar != nil {
		containers = append(containers, *dindSidecar)
	}
	if moliSidecar != nil {
		containers = append(containers, *moliSidecar)
	}

	// Note: Initial message is now sent by agent-provisioner internally after agentapi
	// becomes ready. The initial-message-sender sidecar has been removed.

	// Note: The slack-integration sidecar (claude-posts) has been removed.
	// claude-posts is now launched as a subprocess inside the agentapi container
	// by agent-provisioner (pkg/provisioner/provision.go) after agentapi starts.
	// This avoids running claude-posts twice when stock sessions are used.

	// otelcol runs as a subprocess inside the agentapi container (in-process mode).
	// No sidecar is added here; the provisioner starts otelcol after user context
	// is established so that metrics labels are correct even with stock sessions.

	// Convert config tolerations to corev1 tolerations
	var tolerations []corev1.Toleration
	for _, t := range m.k8sConfig.Tolerations {
		toleration := corev1.Toleration{
			Key:      t.Key,
			Operator: corev1.TolerationOperator(t.Operator),
			Value:    t.Value,
			Effect:   corev1.TaintEffect(t.Effect),
		}
		if t.TolerationSeconds != nil {
			toleration.TolerationSeconds = t.TolerationSeconds
		}
		tolerations = append(tolerations, toleration)
	}

	// Build pod annotations
	podAnnotations := make(map[string]string)

	// Add Prometheus scrape annotations for otelcol sidecar if enabled
	if m.k8sConfig.OtelCollectorEnabled {
		exporterPort := 9090
		if m.k8sConfig.OtelCollectorExporterPort > 0 {
			exporterPort = m.k8sConfig.OtelCollectorExporterPort
		}

		podAnnotations["prometheus.io/scrape"] = "true"
		podAnnotations["prometheus.io/port"] = fmt.Sprintf("%d", exporterPort)
		podAnnotations["prometheus.io/path"] = "/metrics"
	}

	affinity, err := sessionAffinity(m.k8sConfig.Affinity)
	if err != nil {
		return nil, err
	}
	sessionServiceAccount := m.k8sConfig.ServiceAccount
	if sessionServiceAccount == "" {
		sessionServiceAccount = "agentapi-proxy-session"
	}

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            session.DeploymentName(),
			Namespace:       m.namespace,
			Labels:          labels,
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, session.id),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"agentapi.proxy/session-id": session.id,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      labels,
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:           sessionServiceAccount,
					EnableServiceLinks:           boolPtr(!m.k8sConfig.DisableServiceLinks),
					AutomountServiceAccountToken: boolPtr(!m.k8sConfig.DisableServiceAccountToken),
					RestartPolicy:                corev1.RestartPolicyAlways,
					SecurityContext: &corev1.PodSecurityContext{
						FSGroup:    int64Ptr(999),
						RunAsUser:  int64Ptr(999),
						RunAsGroup: int64Ptr(999),
					},
					InitContainers: initContainers,
					Containers:     containers,
					Volumes:        volumes,
					NodeSelector:   m.k8sConfig.NodeSelector,
					Affinity:       affinity,
					Tolerations:    tolerations,
				},
			},
		},
	}
	if dindEnabled && m.k8sConfig.DinDMode == config.KubernetesSessionDinDModePodUserNamespace {
		// Keep DinD's namespace-local root and capabilities out of the node user
		// namespace. Unlike a sandbox RuntimeClass, this uses Kubernetes' native
		// Pod user namespace and needs no node runtime installation.
		deployment.Spec.Template.Spec.HostUsers = boolPtr(false)
	}
	if err := m.applySessionPodTemplateFile(&deployment.Spec.Template); err != nil {
		return nil, err
	}
	if m.k8sConfig.PodResources != nil {
		deployment.Spec.Template.Spec.Resources = m.k8sConfig.PodResources.DeepCopy()
	}
	if dindEnabled && m.k8sConfig.DinDMode == config.KubernetesSessionDinDModeDink {
		if session.workloadIdentity != nil || len(req.Docker.Registries) > 0 {
			return nil, fmt.Errorf("dink does not support workload identities or registry credentials")
		}
		if err := m.configureDink(session.id, deployment); err != nil {
			return nil, err
		}
	}
	if identity := session.workloadIdentity; identity != nil {
		profiles, err := loadWorkloadIdentityProfiles()
		if err != nil {
			return nil, err
		}
		profile, defined := profiles[identity.Profile]
		revision, err := profile.revision()
		if err != nil || !defined || revision != identity.Revision {
			return nil, fmt.Errorf("workload identity profile revision no longer matches")
		}
		if err := applyWorkloadIdentity(&deployment.Spec.Template, profile); err != nil {
			return nil, err
		}
	}
	return deployment, nil
}

func provisionerSciaEnvVars(envVars []corev1.EnvVar) []corev1.EnvVar {
	result := make([]corev1.EnvVar, len(envVars))
	copy(result, envVars)
	for i := range result {
		switch result[i].Name {
		case "NO_PROXY", "no_proxy":
			result[i].Value = sciaNoProxyBase
		case "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO":
			// The combined bundle is created later by the provisioner. Use SCIA's
			// generated CA directly during the initial pull phase.
			result[i].Value = sciaCAPath
		}
	}
	return result
}

func sessionAffinity(value map[string]interface{}) (*corev1.Affinity, error) {
	if len(value) == 0 {
		return nil, nil
	}
	normalized, err := normalizeJSONValue(value)
	if err != nil {
		return nil, fmt.Errorf("failed to normalize session affinity: %w", err)
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal session affinity: %w", err)
	}
	var affinity corev1.Affinity
	if err := json.Unmarshal(data, &affinity); err != nil {
		return nil, fmt.Errorf("failed to parse session affinity: %w", err)
	}
	return &affinity, nil
}

func normalizeJSONValue(value interface{}) (interface{}, error) {
	switch typed := value.(type) {
	case map[string]interface{}:
		normalized := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			value, err := normalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			normalized[key] = value
		}
		return normalized, nil
	case map[interface{}]interface{}:
		normalized := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			stringKey, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("affinity map key must be a string, got %T", key)
			}
			value, err := normalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			normalized[stringKey] = value
		}
		return normalized, nil
	case []interface{}:
		normalized := make([]interface{}, len(typed))
		for index, item := range typed {
			value, err := normalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			normalized[index] = value
		}
		return normalized, nil
	default:
		return value, nil
	}
}

func (m *KubernetesSessionManager) applySessionPodTemplateFile(template *corev1.PodTemplateSpec) error {
	if m.k8sConfig == nil || strings.TrimSpace(m.k8sConfig.SessionPodTemplateFile) == "" {
		return nil
	}

	filename := strings.TrimSpace(m.k8sConfig.SessionPodTemplateFile)
	data, err := os.ReadFile(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read session pod template file %s: %w", filename, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	originalJSON, err := json.Marshal(template)
	if err != nil {
		return fmt.Errorf("failed to marshal generated session pod template: %w", err)
	}
	patchJSON, err := yaml.YAMLToJSON(data)
	if err != nil {
		return fmt.Errorf("failed to parse session pod template file %s: %w", filename, err)
	}
	mergedJSON, err := strategicpatch.StrategicMergePatch(originalJSON, patchJSON, corev1.PodTemplateSpec{})
	if err != nil {
		return fmt.Errorf("failed to merge session pod template file %s: %w", filename, err)
	}

	generated := template.DeepCopy()
	var merged corev1.PodTemplateSpec
	if err := json.Unmarshal(mergedJSON, &merged); err != nil {
		return fmt.Errorf("failed to decode merged session pod template: %w", err)
	}
	restoreSessionPodTemplateInvariants(&merged, generated)
	*template = merged
	log.Printf("[K8S_SESSION] Applied session pod template file: %s", filename)
	return nil
}

func restoreSessionPodTemplateInvariants(template *corev1.PodTemplateSpec, generated *corev1.PodTemplateSpec) {
	if template.Labels == nil {
		template.Labels = map[string]string{}
	}
	for key, value := range generated.Labels {
		if strings.HasPrefix(key, "agentapi.proxy/") || key == "app.kubernetes.io/managed-by" {
			template.Labels[key] = value
		}
	}

	template.Spec.ServiceAccountName = generated.Spec.ServiceAccountName
	template.Spec.EnableServiceLinks = generated.Spec.EnableServiceLinks
	template.Spec.AutomountServiceAccountToken = generated.Spec.AutomountServiceAccountToken
	template.Spec.RestartPolicy = generated.Spec.RestartPolicy
	if generatedDind := findContainerByName(generated.Spec.Containers, "docker-dind"); generatedDind != nil {
		// Keep the selected privileged or rootless DinD boundary intact. Do not
		// let a pod-template patch switch modes or replace the runtime command.
		template.Spec.HostUsers = generated.Spec.HostUsers
		if existing := findContainerByName(template.Spec.Containers, generatedDind.Name); existing != nil {
			existing.SecurityContext = generatedDind.SecurityContext.DeepCopy()
			existing.Command = append([]string(nil), generatedDind.Command...)
			existing.Args = append([]string(nil), generatedDind.Args...)
		} else {
			template.Spec.Containers = append(template.Spec.Containers, *generatedDind)
		}
	}

	// Manager-owned sidecars must not be removed or weakened by a pod template.
	// Moli intentionally binds to loopback, so replacing its generated command or
	// security context could expose CDP outside the session pod.
	if moli := findContainerByName(generated.Spec.Containers, "moli"); moli != nil {
		if existing := findContainerByName(template.Spec.Containers, moli.Name); existing != nil {
			*existing = *moli
		} else {
			template.Spec.Containers = append(template.Spec.Containers, *moli)
		}
		restoreGeneratedVolume(&template.Spec.Volumes, generated.Spec.Volumes, "moli-tmp")
	}

	// Pod template customizations must retain the CLI needed to boot the runner.
	if cli := findContainerByName(generated.Spec.InitContainers, "install-ccplant-cli"); cli != nil {
		if existing := findContainerByName(template.Spec.InitContainers, cli.Name); existing != nil {
			*existing = *cli
		} else {
			template.Spec.InitContainers = append(template.Spec.InitContainers, *cli)
		}
		for _, volume := range generated.Spec.Volumes {
			if volume.Name != "ccplant-cli" {
				continue
			}
			found := false
			for i := range template.Spec.Volumes {
				if template.Spec.Volumes[i].Name == volume.Name {
					template.Spec.Volumes[i] = volume
					found = true
				}
			}
			if !found {
				template.Spec.Volumes = append(template.Spec.Volumes, volume)
			}
		}
	}

	generatedMain := findContainerByName(generated.Spec.Containers, "agentapi")
	if generatedMain == nil {
		return
	}
	for i := range template.Spec.Containers {
		if template.Spec.Containers[i].Name != "agentapi" {
			continue
		}
		if findContainerByName(generated.Spec.InitContainers, "install-ccplant-cli") != nil {
			main := &template.Spec.Containers[i]
			mount := corev1.VolumeMount{Name: "ccplant-cli", MountPath: "/opt/ccplant/bin", ReadOnly: true}
			mounts := make([]corev1.VolumeMount, 0, len(main.VolumeMounts)+1)
			for _, existing := range main.VolumeMounts {
				if existing.Name != mount.Name && existing.MountPath != mount.MountPath {
					mounts = append(mounts, existing)
				}
			}
			main.VolumeMounts = append(mounts, mount)
			env := make([]corev1.EnvVar, 0, len(main.Env)+1)
			for _, existing := range main.Env {
				if existing.Name != proxybinary.EnvName {
					env = append(env, existing)
				}
			}
			main.Env = append(env, corev1.EnvVar{Name: proxybinary.EnvName, Value: sessionCLIPath})
		}
		template.Spec.Containers[i].Image = generatedMain.Image
		template.Spec.Containers[i].ImagePullPolicy = generatedMain.ImagePullPolicy
		template.Spec.Containers[i].WorkingDir = generatedMain.WorkingDir
		template.Spec.Containers[i].Command = generatedMain.Command
		template.Spec.Containers[i].Args = generatedMain.Args
		template.Spec.Containers[i].Ports = generatedMain.Ports
		template.Spec.Containers[i].LivenessProbe = generatedMain.LivenessProbe
		template.Spec.Containers[i].ReadinessProbe = generatedMain.ReadinessProbe
		return
	}
	template.Spec.Containers = append([]corev1.Container{*generatedMain}, template.Spec.Containers...)
}

func restoreGeneratedVolume(target *[]corev1.Volume, generated []corev1.Volume, name string) {
	for _, volume := range generated {
		if volume.Name != name {
			continue
		}
		for i := range *target {
			if (*target)[i].Name == name {
				(*target)[i] = volume
				return
			}
		}
		*target = append(*target, volume)
		return
	}
}

func findContainerByName(containers []corev1.Container, name string) *corev1.Container {
	for i := range containers {
		if containers[i].Name == name {
			return &containers[i]
		}
	}
	return nil
}

// NOTE: The credentialsSyncScript / credentialsSyncSidecarImage / buildCredentialsSyncSidecar
// have been removed. Credentials sync is now handled as a goroutine inside agent-provisioner
// (pkg/provisioner/provision.go) after user context is established. This ensures the
// UserID is always available (stock pool pods have an empty UserID at pod creation time).

// NOTE: The initialMessageSenderScript and buildInitialMessageSenderSidecar have been
// removed. Initial message sending is now handled inside agent-provisioner
// (pkg/provisioner/provision.go) after agentapi starts.

// NOTE: buildSlackSidecar (claude-posts sidecar) has been removed.
// claude-posts is launched as a subprocess inside the agentapi container by
// agent-provisioner (pkg/provisioner/provision.go). Running it as a sidecar
// caused duplicate execution alongside the in-process launch.

// defaultSlackBotTokenSecretKey is the default key within the Secret that holds the Slack bot token
const defaultSlackBotTokenSecretKey = "bot-token"

// deleteWebhookPayloadSecret deletes the webhook payload Secret for a session
// left behind by versions that mounted webhook payloads instead of sending them
// in provision requests.
func (m *KubernetesSessionManager) deleteWebhookPayloadSecret(ctx context.Context, session *KubernetesSession) error {
	secretName := fmt.Sprintf("%s-webhook-payload", session.ServiceName())
	err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	if err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("failed to delete webhook payload secret: %w", err)
	}
	return nil
}

// getInitialMessageFromSecret retrieves the initial message from the session-settings Secret.
// The initial message is stored as the "initial_message" field inside "settings.yaml".
// serviceName follows the pattern "agentapi-session-{id}-svc"; the settings secret is "agentapi-session-{id}-settings".
func (m *KubernetesSessionManager) getInitialMessageFromSecret(ctx context.Context, serviceName string) string {
	settingsSecretName := strings.TrimSuffix(serviceName, "-svc") + "-settings"
	secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, settingsSecretName, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	yamlData, ok := secret.Data["settings.yaml"]
	if !ok {
		return ""
	}
	settings, err := sessionsettings.LoadSettingsFromBytes(yamlData)
	if err != nil {
		return ""
	}
	return settings.InitialMessage
}

// getSessionMetaFromSecret reads the settings secret and returns the SessionMeta
// (including Teams and AgentType) for session restore.
func (m *KubernetesSessionManager) getSessionMetaFromSecret(ctx context.Context, serviceName string) *sessionsettings.SessionMeta {
	settingsSecretName := strings.TrimSuffix(serviceName, "-svc") + "-settings"
	secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, settingsSecretName, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	yamlData, ok := secret.Data["settings.yaml"]
	if !ok {
		return nil
	}
	settings, err := sessionsettings.LoadSettingsFromBytes(yamlData)
	if err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to parse settings.yaml from secret %s: %v", settingsSecretName, err)
		return nil
	}
	return &settings.Session
}

// buildCodexHooksJSON converts a Claude Code settings.json hooks map into the
// equivalent Codex hooks.json structure. The hook entry format is identical between
// the two runtimes, so we copy the hooks subtree directly.
func buildCodexHooksJSON(settingsJSON map[string]interface{}) map[string]interface{} {
	if settingsJSON == nil {
		return nil
	}
	hooksMap, ok := settingsJSON["hooks"].(map[string]interface{})
	if !ok || len(hooksMap) == 0 {
		return nil
	}
	return map[string]interface{}{"hooks": hooksMap}
}

// createOneshotSettingsSecret creates a Secret containing settings.json with Stop hook
// This is used when oneshot is enabled to automatically delete the session after stopping
func (m *KubernetesSessionManager) createOneshotSettingsSecret(
	ctx context.Context,
	session *KubernetesSession,
) error {
	secretName := fmt.Sprintf("%s-oneshot-settings", session.ServiceName())

	// Create settings.json with Stop hook
	settingsJSON := map[string]interface{}{
		"hooks": map[string]interface{}{
			"Stop": []map[string]interface{}{
				{
					"hooks": []map[string]interface{}{
						{
							"type":    "command",
							"command": proxybinary.ShellReference() + " client delete-session --confirm",
						},
					},
				},
			},
		},
	}

	settingsData, err := json.Marshal(settingsJSON)
	if err != nil {
		return fmt.Errorf("failed to marshal oneshot settings: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       m.namespace,
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, session.id),
			Labels: map[string]string{
				"agentapi.proxy/session-id": session.id,
				"agentapi.proxy/user-id":    sanitizeLabelValue(session.Request().UserID),
				"agentapi.proxy/resource":   "oneshot-settings",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"settings.json": settingsData,
		},
	}

	_, err = m.client.CoreV1().Secrets(m.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create oneshot settings secret: %w", err)
	}

	log.Printf("[K8S_SESSION] Created oneshot settings Secret %s for session %s", secretName, session.id)
	return nil
}

// resolveSandboxParams returns effective SandboxParams by merging a referenced SandboxPolicy
// (if PolicyID is set) with the session-level overrides in req.Sandbox.
// Policy domains are prepended; session-level domains are appended on top.
func (m *KubernetesSessionManager) resolveSandboxParams(ctx context.Context, req *entities.RunServerRequest) *entities.SandboxParams {
	if req.Sandbox == nil {
		return nil
	}
	effective := &entities.SandboxParams{
		Enabled:        req.Sandbox.Enabled,
		AllowedDomains: req.Sandbox.AllowedDomains,
		DeniedDomains:  req.Sandbox.DeniedDomains,
		CountMode:      req.Sandbox.CountMode,
	}
	if req.ProvisionSettings != nil && req.ProvisionSettings.Sandbox != nil {
		applied := req.ProvisionSettings.Sandbox
		if applied.PolicyID == req.Sandbox.PolicyID && applied.PolicyVersion != "" {
			effective.PolicyVersion = applied.PolicyVersion
			return effective
		}
	}
	if req.Sandbox.PolicyID == "" || m.sandboxPolicyRepo == nil {
		return effective
	}
	policy, err := m.sandboxPolicyRepo.GetByID(ctx, req.Sandbox.PolicyID)
	if err != nil {
		log.Printf("[K8S_SESSION] sandbox policy %s unavailable; enforcing deny-all: %v", req.Sandbox.PolicyID, err)
		return &entities.SandboxParams{Enabled: true}
	}
	if policy == nil || policy.ID() != req.Sandbox.PolicyID || !policy.MatchesDestination(req.Scope, req.UserID, req.TeamID) {
		return &entities.SandboxParams{Enabled: true}
	}
	effective.PolicyVersion = policy.DomainVersion()
	effective.AllowedDomains = append(policy.AllowedDomains(), effective.AllowedDomains...)
	effective.DeniedDomains = append(policy.DeniedDomains(), effective.DeniedDomains...)
	if policy.CountMode() {
		effective.CountMode = true
	}
	return effective
}

func stockSandboxParams() *entities.SandboxParams {
	return &entities.SandboxParams{Enabled: true, CountMode: true}
}

func applySandboxDefaults(req *entities.RunServerRequest) {
	if req.Sandbox == nil {
		req.Sandbox = &entities.SandboxParams{Enabled: true, CountMode: true}
		return
	}
	req.Sandbox.Enabled = true
	if req.Sandbox.PolicyID == "" && len(req.Sandbox.AllowedDomains) == 0 && len(req.Sandbox.DeniedDomains) == 0 {
		req.Sandbox.CountMode = true
	}
}

func (m *KubernetesSessionManager) applySandboxPolicyToProvisioner(ctx context.Context, stockID string, stockSvc *corev1.Service, sandbox *entities.SandboxParams) error {
	payload := sessionsettings.NewSandboxPolicyPayload(sandbox.AllowedDomains, sandbox.DeniedDomains, sandbox.CountMode)
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal sandbox policy: %w", err)
	}

	url := fmt.Sprintf("http://%s.%s.svc.cluster.local:%d/sandbox-policy", stockSvc.Name, stockSvc.Namespace, ProvisionerPort)
	client := &http.Client{Timeout: 2 * time.Second}
	token := deriveSessionControlToken(m.k8sConfig.ProvisionerToken, stockID)
	return retrySandboxPolicy(ctx, client, url, body, token, payload, 60, 500*time.Millisecond)
}

// retrySandboxPolicy tolerates the window between a stock workload becoming
// claimable and its provisioner HTTP server beginning to listen. Container
// startup can legitimately take longer than the previous five-second retry
// window, especially while nodes are under load.
func retrySandboxPolicy(ctx context.Context, client *http.Client, url string, body []byte, token string, payload sessionsettings.SandboxPolicyPayload, attempts int, delay time.Duration) error {
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := postSandboxPolicy(ctx, client, url, body, token, payload); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return lastErr
}

func postSandboxPolicy(ctx context.Context, client *http.Client, url string, body []byte, token string, payload sessionsettings.SandboxPolicyPayload) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create sandbox policy request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post sandbox policy: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("post sandbox policy returned %s: %s", resp.Status, strings.TrimSpace(string(responseBody)))
	}
	var applied sessionsettings.SandboxPolicyApplyResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&applied); err != nil {
		return fmt.Errorf("decode sandbox policy confirmation: %w", err)
	}
	if applied.Fingerprint != payload.Fingerprint() {
		return fmt.Errorf(
			"sandbox policy confirmation mismatch: fingerprint=%q want=%q",
			applied.Fingerprint, payload.Fingerprint(),
		)
	}
	return nil
}

// buildSandboxContainers returns the init containers (iptables rule generation
// and restore) and sidecar (network-filter proxy) needed for session network sandboxing.
// The sidecar runs as UID 0 (root) so that iptables rules can skip its traffic
// via the "--uid-owner 0" match, preventing redirect loops.
func (m *KubernetesSessionManager) buildSandboxContainers(sandbox *entities.SandboxParams, controlToken string) ([]corev1.Container, *corev1.Container, []corev1.EnvVar) {
	var filterEnvVars []corev1.EnvVar
	if sandbox != nil && len(sandbox.AllowedDomains) > 0 {
		filterEnvVars = []corev1.EnvVar{
			{Name: "NETWORK_FILTER_ALLOWED_DOMAINS", Value: strings.Join(sandbox.AllowedDomains, ",")},
		}
	} else if sandbox != nil && len(sandbox.DeniedDomains) > 0 {
		filterEnvVars = []corev1.EnvVar{
			{Name: "NETWORK_FILTER_DENIED_DOMAINS", Value: strings.Join(sandbox.DeniedDomains, ",")},
		}
	}
	if sandbox != nil && sandbox.CountMode {
		filterEnvVars = append(filterEnvVars, corev1.EnvVar{Name: "NETWORK_FILTER_COUNT_MODE", Value: "true"})
	}

	rootUID := int64(0)
	falseVal := false

	nfaImage := m.k8sConfig.NetworkFilterImage
	nfaConfig := buildNFAConfig(sandbox)

	initResources := buildResourceRequirements(m.k8sConfig.NetworkFilterInitCPURequest, m.k8sConfig.NetworkFilterInitCPULimit, m.k8sConfig.NetworkFilterInitMemoryRequest, m.k8sConfig.NetworkFilterInitMemoryLimit)

	generateRulesInitContainer := corev1.Container{
		Name:            "network-filter-generate-iptables",
		Image:           nfaImage,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Command: []string{"/bin/sh", "-ec", `
printf '%s' "$NFA_CONFIG" > /tmp/nfa-config.yaml
exec nfa setup-iptables --output /etc/iptables/rules.v4 --config /tmp/nfa-config.yaml
`},
		Env: []corev1.EnvVar{{Name: "NFA_CONFIG", Value: nfaConfig}},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:    &rootUID,
			RunAsNonRoot: &falseVal,
		},
		Resources: initResources,
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      "sandbox-iptables",
				MountPath: "/etc/iptables",
			},
		},
	}

	restoreRulesInitContainer := corev1.Container{
		Name:            "network-filter-setup",
		Image:           nfaImage,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Command:         []string{"iptables-restore", "/etc/iptables/rules.v4"},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:    &rootUID,
			RunAsNonRoot: &falseVal,
			Capabilities: &corev1.Capabilities{
				Add: []corev1.Capability{"NET_ADMIN"},
			},
		},
		Resources: initResources,
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      "sandbox-iptables",
				MountPath: "/etc/iptables",
				ReadOnly:  true,
			},
		},
	}

	proxyAddr := fmt.Sprintf("http://127.0.0.1:%d", nfaProxyPort)

	sidecar := corev1.Container{
		Name:            "network-filter",
		Image:           nfaImage,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Command:         []string{"/bin/sh", "-ec"},
		Args: []string{fmt.Sprintf(
			"exec nfa proxy --listen-address 127.0.0.1:3128 --canary-domain %s 2>%s",
			sessionsettings.SandboxCanaryDomain, nfaLogPath,
		)},
		Env: append(filterEnvVars, corev1.EnvVar{Name: "NETWORK_FILTER_CONTROL_TOKEN", Value: controlToken}),
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                &rootUID,
			RunAsNonRoot:             &falseVal,
			AllowPrivilegeEscalation: &falseVal,
			Capabilities: &corev1.Capabilities{
				Add: []corev1.Capability{"NET_ADMIN"},
			},
		},
		Resources: buildResourceRequirements(m.k8sConfig.NetworkFilterCPURequest, m.k8sConfig.NetworkFilterCPULimit, m.k8sConfig.NetworkFilterMemoryRequest, m.k8sConfig.NetworkFilterMemoryLimit),
		Ports: []corev1.ContainerPort{
			{Name: "proxy", ContainerPort: int32(nfaProxyPort), Protocol: corev1.ProtocolTCP},
		},
		Lifecycle: &corev1.Lifecycle{
			PreStop: &corev1.LifecycleHandler{
				Exec: &corev1.ExecAction{Command: []string{"/bin/sh", "-c", networkFilterPreStopScript()}},
			},
		},
	}

	// Inject HTTP_PROXY / HTTPS_PROXY env vars into the main container so that
	// proxy-aware clients (curl, Go's http.Client, pip, npm, etc.) route all
	// HTTP and HTTPS traffic through the sidecar via CONNECT tunnels.
	// This covers non-standard ports and avoids SNI-peeking for HTTPS.
	// Cluster-internal requests must pass through nfa: direct connections would be
	// rejected by the sandbox's default TCP rule. nfa always bypasses *.svc.cluster.local.
	// Anthropic API endpoints bypass the proxy so Claude API calls always succeed.
	noProxy := "127.0.0.1,localhost,anthropic.com,*.anthropic.com"
	proxyEnvVars := []corev1.EnvVar{
		{Name: "HTTP_PROXY", Value: proxyAddr},
		{Name: "HTTPS_PROXY", Value: proxyAddr},
		{Name: "http_proxy", Value: proxyAddr},
		{Name: "https_proxy", Value: proxyAddr},
		{Name: "NO_PROXY", Value: noProxy},
		{Name: "no_proxy", Value: noProxy},
	}

	return []corev1.Container{generateRulesInitContainer, restoreRulesInitContainer}, &sidecar, proxyEnvVars
}

const networkFilterProvisionerDrainSeconds = 25

func networkFilterPreStopScript() string {
	return fmt.Sprintf(`i=0; while [ "$i" -lt %d ] && [ -S %s ]; do sleep 1; i=$((i+1)); done`, networkFilterProvisionerDrainSeconds, provisionerSocketPath)
}

func (m *KubernetesSessionManager) buildMoliSidecar() *corev1.Container {
	port := m.k8sConfig.MoliPort
	args := []string{"serve", "--host", "127.0.0.1", "--port", strconv.Itoa(port)}
	if m.k8sConfig.MoliLayout {
		args = append(args, "--layout")
	}
	trueVal := true
	falseVal := false
	uid := int64(999)
	// Kubelet HTTP/TCP probes target the Pod IP, but Moli intentionally only
	// listens on loopback so its unauthenticated CDP endpoint is not exposed to
	// other Pods. Run the probe inside the container to exercise that loopback
	// endpoint without weakening the bind address.
	probeCommand := fmt.Sprintf(`exec 3<>/dev/tcp/127.0.0.1/%d; printf 'GET /json/version HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3; IFS= read -r line <&3; [[ "$line" == *" 200 "* ]]`, port)
	probe := func() corev1.ProbeHandler {
		return corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"/bin/bash", "-ec", probeCommand}}}
	}
	return &corev1.Container{
		Name:            "moli",
		Image:           m.k8sConfig.MoliImage,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Args:            args,
		Ports:           []corev1.ContainerPort{{Name: "moli-cdp", ContainerPort: int32(port), Protocol: corev1.ProtocolTCP}},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser: &uid, RunAsGroup: &uid, RunAsNonRoot: &trueVal,
			AllowPrivilegeEscalation: &falseVal, ReadOnlyRootFilesystem: &trueVal,
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		Resources: buildResourceRequirements(
			m.k8sConfig.MoliCPURequest, m.k8sConfig.MoliCPULimit,
			m.k8sConfig.MoliMemoryRequest, m.k8sConfig.MoliMemoryLimit,
		),
		VolumeMounts:   []corev1.VolumeMount{{Name: "moli-tmp", MountPath: "/tmp"}},
		StartupProbe:   &corev1.Probe{ProbeHandler: probe(), PeriodSeconds: 1, FailureThreshold: 30},
		ReadinessProbe: &corev1.Probe{ProbeHandler: probe(), PeriodSeconds: 5, FailureThreshold: 3},
		LivenessProbe:  &corev1.Probe{ProbeHandler: probe(), PeriodSeconds: 10, FailureThreshold: 3},
	}
}

func buildNFAConfig(sandbox *entities.SandboxParams) string {
	mode := "denylist"
	domains := []string(nil)
	countMode := false
	if sandbox != nil {
		countMode = sandbox.CountMode
		switch {
		case len(sandbox.AllowedDomains) > 0:
			mode = "allowlist"
			domains = sandbox.AllowedDomains
		case len(sandbox.DeniedDomains) > 0:
			domains = sandbox.DeniedDomains
		default:
			mode = "allowlist"
		}
	}
	if mode == "allowlist" {
		domains = append(domains, sessionsettings.SandboxLocalAddressRanges...)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "filter:\n  mode: %s\n  countMode: %t\n  domains:\n", mode, countMode)
	for _, domain := range domains {
		fmt.Fprintf(&b, "    - %s\n", strconv.Quote(domain))
	}
	b.WriteString("deferredPolicy: false\n")
	return b.String()
}

const (
	sciaCAPath       = "/etc/scia/mitm/ca.pem"
	sciaCABundlePath = "/tmp/scia-ca-bundle.pem"
	sciaNoProxyBase  = "127.0.0.1,localhost,.svc.cluster.local,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,anthropic.com,*.anthropic.com"
)

func (m *KubernetesSessionManager) sciaSessionSidecarEnabled(req *entities.RunServerRequest) bool {
	return m.config != nil && m.config.Scia.Enabled && m.config.Scia.SessionSidecarEnabled
}

func (m *KubernetesSessionManager) buildSciaSidecarContainers(req *entities.RunServerRequest, sandboxEnabled bool, userToken string) (*corev1.Container, *corev1.Container, []corev1.EnvVar) {
	scia := m.config.Scia
	port := scia.SessionSidecarPort
	if port == 0 {
		port = 18081
	}
	userNamespace := scia.UserNamespace
	if userNamespace == "" {
		userNamespace = sanitizeSciaDynamicUserID(req.UserID)
	}
	if userNamespace == "" {
		userNamespace = "default"
	}
	credentialID := scia.Credential
	if credentialID == "" {
		credentialID = userNamespace + ".google"
	}
	hosts := scia.GoogleHosts
	if len(hosts) == 0 {
		hosts = []string{"www.googleapis.com"}
	}
	paths := scia.GooglePaths
	if len(paths) == 0 {
		paths = []string{"/calendar/v3/*"}
	}
	todoistCredentialID := scia.TodoistCredential
	if todoistCredentialID == "" {
		todoistCredentialID = userNamespace + ".todoist"
	}
	todoistHosts := scia.TodoistHosts
	if len(todoistHosts) == 0 {
		todoistHosts = []string{"api.todoist.com"}
	}
	todoistPaths := scia.TodoistPaths
	if len(todoistPaths) == 0 {
		todoistPaths = []string{"/api/v1/*"}
	}

	configYAML := buildSciaSidecarConfigYAML(m.namespace, userNamespace, credentialID, todoistCredentialID, userToken, port, hosts, paths, todoistHosts, todoistPaths, sandboxEnabled)
	configScript := fmt.Sprintf("cat > /etc/scia-config/config.yaml <<'EOF'\n%sEOF\n", configYAML)

	initContainer := corev1.Container{
		Name:            "scia-config",
		Image:           defaultIfEmpty(scia.SessionSidecarConfigImage, "busybox:1.36"),
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Command:         []string{"sh", "-c", configScript},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "scia-config", MountPath: "/etc/scia-config"},
		},
	}

	sidecar := corev1.Container{
		Name:            "scia-proxy",
		Image:           defaultIfEmpty(scia.SessionSidecarImage, "ghcr.io/takutakahashi/scia:0.17.0"),
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Args:            []string{"-config", "/etc/scia-config/config.yaml"},
		Ports: []corev1.ContainerPort{
			{Name: "scia-proxy", ContainerPort: int32(port), Protocol: corev1.ProtocolTCP},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "scia-config", MountPath: "/etc/scia-config", ReadOnly: true},
			{Name: "scia-mitm-ca", MountPath: "/etc/scia/mitm"},
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{
					Port: intstr.FromInt(port),
				},
			},
			InitialDelaySeconds: 2,
			PeriodSeconds:       2,
		},
	}

	proxyAddr := fmt.Sprintf("http://127.0.0.1:%d", port)
	noProxy := mergeNoProxy(sciaNoProxyBase, scia.NoProxy)
	envVars := []corev1.EnvVar{
		{Name: "HTTP_PROXY", Value: proxyAddr},
		{Name: "HTTPS_PROXY", Value: proxyAddr},
		{Name: "http_proxy", Value: proxyAddr},
		{Name: "https_proxy", Value: proxyAddr},
		{Name: "NO_PROXY", Value: noProxy},
		{Name: "no_proxy", Value: noProxy},
		{Name: "SSL_CERT_FILE", Value: sciaCABundlePath},
		{Name: "REQUESTS_CA_BUNDLE", Value: sciaCABundlePath},
		{Name: "CURL_CA_BUNDLE", Value: sciaCABundlePath},
		{Name: "GIT_SSL_CAINFO", Value: sciaCABundlePath},
		{Name: "NODE_EXTRA_CA_CERTS", Value: sciaCAPath},
		{Name: "AGENTAPI_SCIA_PROXY_URL", Value: proxyAddr},
		{Name: "AGENTAPI_SCIA_GOOGLE_CREDENTIAL", Value: credentialID},
		{Name: "AGENTAPI_SCIA_TODOIST_CREDENTIAL", Value: todoistCredentialID},
		{Name: "AGENTAPI_SCIA_USER_NAMESPACE", Value: userNamespace},
	}

	return &initContainer, &sidecar, envVars
}

func buildSciaSidecarConfigYAML(namespace, userNamespace, credentialID, todoistCredentialID, userToken string, port int, hosts, paths, todoistHosts, todoistPaths []string, useNFA bool) string {
	var b strings.Builder
	b.WriteString("server:\n")
	b.WriteString("  mode: proxy\n")
	fmt.Fprintf(&b, "  listen: %q\n", fmt.Sprintf("0.0.0.0:%d", port))
	if useNFA {
		b.WriteString("  backendProxy:\n")
		fmt.Fprintf(&b, "    url: %q\n", fmt.Sprintf("http://127.0.0.1:%d", nfaProxyPort))
	}
	b.WriteString("  integrations:\n")
	b.WriteString("    google:\n")
	b.WriteString("      hosts:\n")
	for _, host := range hosts {
		fmt.Fprintf(&b, "        - %q\n", host)
	}
	b.WriteString("    todoist:\n")
	b.WriteString("      hosts:\n")
	for _, host := range todoistHosts {
		fmt.Fprintf(&b, "        - %q\n", host)
	}
	b.WriteString("  mitm:\n")
	fmt.Fprintf(&b, "    caCertPath: %q\n", sciaCAPath)
	b.WriteString("    caKeyPath: \"/etc/scia/mitm/ca.key\"\n")
	b.WriteString("  secrets:\n")
	b.WriteString("    mode: kubernetes\n")
	b.WriteString("    kubernetes:\n")
	fmt.Fprintf(&b, "      namespace: %q\n", namespace)
	b.WriteString("      dynamicUsers: true\n")
	b.WriteString("      dynamicUserSecretNamePrefix: \"scia-oauth-\"\n")
	b.WriteString("credentials:\n")
	fmt.Fprintf(&b, "  - id: %q\n", credentialID)
	b.WriteString("    type: google-oauth-refresh-token\n")
	b.WriteString("    params:\n")
	fmt.Fprintf(&b, "      user: %q\n", userNamespace)
	fmt.Fprintf(&b, "      token_broker_url: %q\n", sciaTokenBrokerURL(namespace, "google", userToken))
	fmt.Fprintf(&b, "  - id: %q\n", todoistCredentialID)
	b.WriteString("    type: todoist-oauth-refresh-token\n")
	b.WriteString("    params:\n")
	fmt.Fprintf(&b, "      user: %q\n", userNamespace)
	fmt.Fprintf(&b, "      token_broker_url: %q\n", sciaTokenBrokerURL(namespace, "todoist", userToken))
	b.WriteString("rules:\n")
	b.WriteString("  - name: inject-google-oauth-token\n")
	b.WriteString("    hosts:\n")
	for _, host := range hosts {
		fmt.Fprintf(&b, "      - %q\n", host)
	}
	b.WriteString("    paths:\n")
	for _, path := range paths {
		fmt.Fprintf(&b, "      - %q\n", path)
	}
	b.WriteString("    action: allow\n")
	b.WriteString("    credentials:\n")
	fmt.Fprintf(&b, "      - %q\n", credentialID)
	b.WriteString("  - name: inject-todoist-oauth-token\n")
	b.WriteString("    hosts:\n")
	for _, host := range todoistHosts {
		fmt.Fprintf(&b, "      - %q\n", host)
	}
	b.WriteString("    paths:\n")
	for _, path := range todoistPaths {
		fmt.Fprintf(&b, "      - %q\n", path)
	}
	b.WriteString("    action: allow\n")
	b.WriteString("    credentials:\n")
	fmt.Fprintf(&b, "      - %q\n", todoistCredentialID)
	return b.String()
}

func sciaTokenBrokerURL(namespace, provider, userToken string) string {
	brokerURL := fmt.Sprintf("http://scia-oauth.%s.svc.cluster.local:8081/oauth/%s/token", namespace, url.PathEscape(provider))
	if userToken == "" {
		return brokerURL
	}
	return brokerURL + "?user_token=" + url.QueryEscape(userToken)
}

var sciaDynamicUserInvalidChars = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeSciaDynamicUserID(value string) string {
	value = strings.ToLower(value)
	value = sciaDynamicUserInvalidChars.ReplaceAllString(value, "-")
	value = strings.Trim(value, "-")
	if value == "" {
		return "default"
	}
	if len(value) > 63 {
		value = strings.Trim(value[:63], "-")
	}
	if value == "" {
		return "default"
	}
	return value
}

// buildDinDContainers returns the DinD sidecar container, env vars for the main container,
// and extra volumes needed for Docker-in-Docker support.
// The DinD daemon listens on loopback TCP port 2375 (no TLS) so it is reachable
// only by containers in the same Pod network namespace.
// The main container gets DOCKER_HOST=tcp://127.0.0.1:2375 to connect to the daemon.
func (m *KubernetesSessionManager) buildDinDContainers(docker *sessionsettings.DockerConfig) (*corev1.Container, []corev1.EnvVar, []corev1.Volume) {
	dindImage := m.k8sConfig.DinDImage
	if dindImage == "" {
		dindImage = "docker:dind"
	}

	trueVal := true
	falseVal := false
	rootUID := int64(0)

	dindArgs := []string{"dockerd", "--host=tcp://127.0.0.1:2375", "--tls=false"}
	var command []string
	securityContext := &corev1.SecurityContext{
		Privileged:   &trueVal,
		RunAsUser:    &rootUID,
		RunAsNonRoot: &falseVal,
	}
	if m.k8sConfig.DinDMode == config.KubernetesSessionDinDModePodUserNamespace {
		rootGID := int64(0)
		unmaskedProcMount := corev1.UnmaskedProcMount
		command = []string{"/bin/sh", "-ec"}
		dindArgs = []string{
			`cat >/tmp/ccplant-userns-runc <<'EOF'
#!/bin/sh
bundle=
take_bundle=false
for arg in "$@"; do
  if "$take_bundle"; then bundle=$arg; take_bundle=false; fi
  case "$arg" in
    --bundle) take_bundle=true ;;
    --bundle=*) bundle=${arg#--bundle=} ;;
  esac
done
if [ -n "$bundle" ] && [ -f "$bundle/config.json" ]; then
  sed -i \
    -e 's/,"cgroupsPath"[[:space:]]*:[[:space:]]*"[^"]*"//' \
    -e 's/"cgroupsPath"[[:space:]]*:[[:space:]]*"[^"]*",//' \
    "$bundle/config.json"
fi
exec runc --rootless=true "$@"
EOF
chmod 0755 /tmp/ccplant-userns-runc
exec "$@"`,
			"dind-bootstrap",
			"dockerd",
			"--host=tcp://127.0.0.1:2375",
			"--tls=false",
			"--storage-driver=vfs",
			"--add-runtime=ccplant-userns=/tmp/ccplant-userns-runc",
			"--default-runtime=ccplant-userns",
		}
		securityContext = &corev1.SecurityContext{
			Privileged:   &falseVal,
			RunAsUser:    &rootUID,
			RunAsGroup:   &rootGID,
			RunAsNonRoot: &falseVal,
			// These capabilities are scoped to the Pod user namespace because
			// hostUsers=false. They cannot act on the node user namespace.
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add: []corev1.Capability{
					"SYS_ADMIN", "NET_ADMIN", "SYS_CHROOT", "MKNOD",
					"SETUID", "SETGID", "SETPCAP", "SETFCAP",
					"DAC_OVERRIDE", "CHOWN", "FOWNER", "FSETID", "KILL",
					"AUDIT_WRITE", "NET_BIND_SERVICE", "NET_RAW",
				},
			},
			// Nested container runtimes need mount(2) and namespace creation.
			ProcMount:       &unmaskedProcMount,
			SeccompProfile:  &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
			AppArmorProfile: &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
		}
	}
	if docker != nil {
		for _, reg := range docker.Registries {
			if reg.Insecure && reg.Server != "" {
				dindArgs = append(dindArgs, "--insecure-registry="+reg.Server)
			}
		}
	}

	sidecar := corev1.Container{
		Name:            "docker-dind",
		Image:           dindImage,
		ImagePullPolicy: corev1.PullPolicy(m.k8sConfig.ImagePullPolicy),
		Command:         command,
		Args:            dindArgs,
		SecurityContext: securityContext,
		Resources: buildResourceRequirements(
			m.k8sConfig.DinDCPURequest,
			m.k8sConfig.DinDCPULimit,
			m.k8sConfig.DinDMemoryRequest,
			m.k8sConfig.DinDMemoryLimit,
		),
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      "docker-storage",
				MountPath: "/var/lib/docker",
			},
			{
				Name:      "workdir",
				MountPath: "/home/agentapi/workdir",
			},
		},
	}

	volumes := []corev1.Volume{
		{
			Name: "docker-storage",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	}

	// Resolve registry secret from per-session config.
	var registrySecretName string
	if docker != nil {
		for _, reg := range docker.Registries {
			if reg.SecretName != "" {
				registrySecretName = reg.SecretName
				break
			}
		}
	}

	if registrySecretName != "" {
		sidecar.VolumeMounts = append(sidecar.VolumeMounts, corev1.VolumeMount{
			Name:      "docker-registry-config",
			MountPath: "/root/.docker/config.json",
			SubPath:   "config.json",
			ReadOnly:  true,
		})
		volumes = append(volumes, corev1.Volume{
			Name: "docker-registry-config",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: registrySecretName,
					Optional:   boolPtr(true),
				},
			},
		})
	}

	// Set DOCKER_HOST in the main container so docker CLI commands connect to the DinD daemon.
	mainEnvVars := []corev1.EnvVar{
		{Name: "DOCKER_HOST", Value: "tcp://127.0.0.1:2375"},
	}

	return &sidecar, mainEnvVars, volumes
}

func defaultIfEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// buildResourceRequirements constructs a corev1.ResourceRequirements from string quantities.
// Any empty string is silently omitted, allowing partial specification.
func buildResourceRequirements(cpuReq, cpuLim, memReq, memLim string) corev1.ResourceRequirements {
	requests := corev1.ResourceList{}
	limits := corev1.ResourceList{}
	if cpuReq != "" {
		requests[corev1.ResourceCPU] = resource.MustParse(cpuReq)
	}
	if memReq != "" {
		requests[corev1.ResourceMemory] = resource.MustParse(memReq)
	}
	if cpuLim != "" {
		limits[corev1.ResourceCPU] = resource.MustParse(cpuLim)
	}
	if memLim != "" {
		limits[corev1.ResourceMemory] = resource.MustParse(memLim)
	}
	return corev1.ResourceRequirements{Requests: requests, Limits: limits}
}

// buildVolumes builds the volume configuration for the session pod
func (m *KubernetesSessionManager) buildVolumes(session *KubernetesSession) []corev1.Volume {
	// Build workdir volume - use PVC if enabled, otherwise EmptyDir
	var workdirVolume corev1.Volume
	if m.isPVCEnabled() {
		workdirVolume = corev1.Volume{
			Name: "workdir",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: session.PVCName(),
				},
			},
		}
	} else {
		workdirVolume = corev1.Volume{
			Name: "workdir",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		}
	}

	// Note: credentials are no longer mounted as a volume. Instead they are
	// embedded in SessionSettings.Credentials and written to ~/.codex/auth.json
	// by the provisioner at startup. The runCredentialsSync goroutine then
	// watches the file and syncs any changes back to the Secret.

	volumes := []corev1.Volume{
		// Workdir volume (PVC or EmptyDir based on configuration)
		workdirVolume,
		// dot-claude EmptyDir – used by main container for Claude Code settings
		{
			Name: "dot-claude",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		// Shared Docker CLI configuration. The provisioner writes registry
		// credentials here and executor-side docker commands consume them.
		{
			Name: "dot-docker",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	}

	// Add notification subscription Secret volume (source for init container)
	// Secret name follows the pattern: notification-subscriptions-{userID}
	notificationSecretName := fmt.Sprintf("notification-subscriptions-%s", sanitizeLabelValue(session.Request().UserID))
	volumes = append(volumes, corev1.Volume{
		Name: "notification-subscriptions-source",
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: notificationSecretName,
				Optional:   boolPtr(true), // Optional - user may not have subscriptions
			},
		},
	})
	if request := session.Request(); request != nil {
		for index, storage := range request.Storages {
			if storage.Kind != entities.StorageKindObjectSnapshot || storage.Managed {
				continue
			}
			volume := corev1.Volume{Name: storageVolumeName(index)}
			volume.EmptyDir = &corev1.EmptyDirVolumeSource{}
			volumes = append(volumes, volume)
		}
	}

	// session-settings Secret – optional volume for Pod restart auto-provisioning.
	// Created after successful provisioning; not present on first startup.
	sessionSettingsSecretName := fmt.Sprintf("agentapi-session-%s-settings", session.id)
	optionalTrue := true
	volumes = append(volumes, corev1.Volume{
		Name: "session-settings",
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: sessionSettingsSecretName,
				Optional:   &optionalTrue,
			},
		},
	})

	// Note: The "initial-message-state" EmptyDir volume is no longer needed because
	// the initial-message-sender sidecar has been removed. Initial message sending
	// is now handled internally by agent-provisioner.

	// No otelcol ConfigMap volume needed: otelcol runs as an in-process subprocess
	// and generates its config file at /tmp/otelcol-config.yaml at provisioning time.

	return volumes
}

// createService creates a Service for the session
func (m *KubernetesSessionManager) createService(ctx context.Context, session *KubernetesSession) error {
	return m.createServiceWithLabels(ctx, session, m.buildLabels(session))
}

func (m *KubernetesSessionManager) createServiceWithLabels(ctx context.Context, session *KubernetesSession, labels map[string]string) error {
	annotations := map[string]string{
		"agentapi.proxy/created-at": session.startedAt.Format(time.RFC3339),
		"agentapi.proxy/updated-at": session.startedAt.Format(time.RFC3339),
		"agentapi.proxy/team-id":    session.Request().TeamID, // Store original team_id (unsanitized)
	}
	if session.Request().AgentType != "" {
		annotations["agentapi.proxy/agent-type"] = session.Request().AgentType
	}
	// Store initial message in annotation so all proxy replicas can read it immediately,
	// without waiting for the settings Secret (which is created asynchronously).
	if session.Request().InitialMessage != "" {
		annotations["agentapi.proxy/initial-message"] = session.Request().InitialMessage
	}
	// Record the initial message time as the last message time for all sessions.
	// This annotation is updated by SendMessage when follow-up messages arrive.
	annotations["agentapi.proxy/last-message-at"] = session.startedAt.UTC().Format(time.RFC3339)
	if session.Request().SessionTTL != "" {
		annotations["agentapi.proxy/session-ttl"] = session.Request().SessionTTL
	}

	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        session.ServiceName(),
			Namespace:   m.namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: corev1.ServiceSpec{
			Type:      corev1.ServiceTypeClusterIP,
			ClusterIP: corev1.ClusterIPNone,
			Selector: map[string]string{
				"agentapi.proxy/session-id": session.id,
			},
			Ports: m.buildServicePorts(session),
		},
	}

	created, err := m.client.CoreV1().Services(m.namespace).Create(ctx, service, metav1.CreateOptions{})
	if err == nil {
		session.setServiceUID(string(created.UID))
	}
	return err
}

func (m *KubernetesSessionManager) sessionServiceOwnerReferences(ctx context.Context, sessionID string) []metav1.OwnerReference {
	if m == nil || m.client == nil {
		return nil
	}
	svcName := fmt.Sprintf("agentapi-session-%s-svc", sessionID)
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, svcName, metav1.GetOptions{})
	if err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to get Service %s for owner reference: %v", svcName, err)
		return nil
	}
	return []metav1.OwnerReference{
		{
			APIVersion: "v1",
			Kind:       "Service",
			Name:       svc.Name,
			UID:        svc.UID,
		},
	}
}

// watchSession monitors the session deployment status
func (m *KubernetesSessionManager) watchSession(ctx context.Context, session *KubernetesSession) {
	defer func() {
		log.Printf("[K8S_SESSION] Session %s watch ended", session.id)
	}()
	// Wait for deployment to be ready
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	timeout := time.After(time.Duration(m.k8sConfig.PodStartTimeout) * time.Second)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[K8S_SESSION] Session %s context cancelled", session.id)
			return

		case <-timeout:
			log.Printf("[K8S_SESSION] Session %s startup timeout", session.id)
			session.SetStatusMessage("Timed out waiting for the session workload to become ready")
			session.SetStatus("timeout")
			return

		case <-ticker.C:
			ready, err := m.isSessionWorkloadReady(context.Background(), session)
			if err != nil {
				if errors.IsNotFound(err) {
					log.Printf("[K8S_SESSION] Workload %s not found, session may have been deleted", session.DeploymentName())
					return
				}
				log.Printf("[K8S_SESSION] Error getting workload: %v", err)
				continue
			}

			// Check workload status
			if ready {
				session.setStartingBeforeProvision()
				log.Printf("[K8S_SESSION] Session %s Pod is ready", session.id)

				log.Printf("[K8S_SESSION] Waiting for pull provision request to become ready for session %s", session.id)
				if !m.waitForPullProvisioner(ctx, session) {
					return
				}
				if err := m.ScheduleSessionSuspend(ctx, session.ID()); err != nil {
					log.Printf("[K8S_SESSION] Failed to schedule initial suspend for session %s: %v", session.id, err)
				}

				// Continue watching deployment health. Runtime status is pushed outbound.
				m.runDeploymentStatusWatcher(ctx, session)
				return
			}

			session.setStartingBeforeProvision()
		}
	}
}

// watchDeploymentStatus continuously watches the deployment status after it becomes ready
func (m *KubernetesSessionManager) watchDeploymentStatus(ctx context.Context, session *KubernetesSession) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			ready, err := m.isSessionWorkloadReady(context.Background(), session)
			if err != nil {
				if errors.IsNotFound(err) {
					if session.Status() != "suspended" {
						session.SetStatus("stopped")
					}
					return
				}
				continue
			}

			if !ready {
				session.SetStatus("unhealthy")
			} else {
				// Kubernetes readiness can recover an infrastructure-health failure,
				// but it must not erase terminal application/provisioning failures.
				// In particular, a Pod remains Ready after clone/provisioning errors.
				current := session.Status()
				if statusCanRecoverFromWorkloadReadiness(current) {
					session.SetStatus("active")
				}
			}
		}
	}
}

func (m *KubernetesSessionManager) startDeploymentStatusWatcher(ctx context.Context, session *KubernetesSession) bool {
	if !session.deploymentWatcherActive.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer session.deploymentWatcherActive.Store(false)
		m.watchDeploymentStatus(ctx, session)
	}()
	return true
}

func (m *KubernetesSessionManager) runDeploymentStatusWatcher(ctx context.Context, session *KubernetesSession) {
	if !session.deploymentWatcherActive.CompareAndSwap(false, true) {
		return
	}
	defer session.deploymentWatcherActive.Store(false)
	m.watchDeploymentStatus(ctx, session)
}

func (m *KubernetesSessionManager) startWorkloadStatusWatchers(ctx context.Context, session *KubernetesSession) {
	m.startDeploymentStatusWatcher(ctx, session)
}

func statusWatcherTerminal(status string) bool {
	switch status {
	case "stopped", "suspended", "error", "timeout":
		return true
	default:
		return false
	}
}

func statusCanRecoverFromWorkloadReadiness(status string) bool {
	return status == "unhealthy" || status == "stopped"
}

func (m *KubernetesSessionManager) cleanupFailedStockCreation(ctx context.Context, session *KubernetesSession) error {
	if _, fromHeartbeat := ctx.Value(allocatedRunnerIDsKey{}).([]string); fromHeartbeat {
		return m.deleteSessionResources(ctx, session)
	}
	return m.cleanupStockSessionResources(session)
}

// cleanupStockSessionResources deliberately does not inherit the request
// context. Stock creation failures commonly happen because that context has
// expired; reusing it would make every cleanup call fail immediately and leak
// the workload's CPU and memory reservations.
func (m *KubernetesSessionManager) cleanupStockSessionResources(session *KubernetesSession) error {
	timeout := time.Duration(m.k8sConfig.PodStopTimeout) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return m.deleteSessionResources(ctx, session)
}

// deleteSessionResources deletes all Kubernetes resources for a session
func (m *KubernetesSessionManager) deleteSessionResources(ctx context.Context, session *KubernetesSession) error {
	deletePolicy := metav1.DeletePropagationForeground
	deleteOptions := metav1.DeleteOptions{
		PropagationPolicy: &deletePolicy,
	}

	var errs []string

	// Delete Service
	err := m.client.CoreV1().Services(m.namespace).Delete(ctx, session.ServiceName(), deleteOptions)
	if err != nil && !errors.IsNotFound(err) {
		errs = append(errs, fmt.Sprintf("service: %v", err))
	}

	// Delete workload. Try both kinds so sessions created before a PVC setting
	// change are cleaned up correctly.
	err = m.client.AppsV1().Deployments(m.namespace).Delete(ctx, session.DeploymentName(), deleteOptions)
	if err != nil && !errors.IsNotFound(err) {
		errs = append(errs, fmt.Sprintf("deployment: %v", err))
	}
	err = m.client.CoreV1().Pods(m.namespace).Delete(ctx, session.DeploymentName(), deleteOptions)
	if err != nil && !errors.IsNotFound(err) {
		errs = append(errs, fmt.Sprintf("pod: %v", err))
	}

	// Delete PVC if present. Do not depend on the current PVC setting because
	// old sessions may predate the setting.
	err = m.client.CoreV1().PersistentVolumeClaims(m.namespace).Delete(ctx, session.PVCName(), deleteOptions)
	if err != nil && !errors.IsNotFound(err) {
		errs = append(errs, fmt.Sprintf("pvc: %v", err))
	}

	// Delete webhook payload Secret
	if err := m.deleteWebhookPayloadSecret(ctx, session); err != nil {
		errs = append(errs, fmt.Sprintf("webhook-payload-secret: %v", err))
	}

	// Delete session settings Secret
	if err := m.deleteSessionSettingsSecret(ctx, session); err != nil {
		errs = append(errs, fmt.Sprintf("session-settings-secret: %v", err))
	}

	// Delete oneshot settings Secret (bug fix - was not being deleted before)
	if err := m.deleteOneshotSettingsSecret(ctx, session); err != nil {
		errs = append(errs, fmt.Sprintf("oneshot-settings-secret: %v", err))
	}

	if err := m.deleteProvisionRequest(ctx, session.id); err != nil {
		errs = append(errs, fmt.Sprintf("provision-request-secret: %v", err))
	}

	// Delete every Secret associated with the session, including allocation,
	// runner credential, and any resource types added in the future. Owner
	// references normally let Kubernetes garbage-collect these with the Service,
	// but they can be absent when creation only partially completed. Keeping this
	// label-based sweep makes explicit session deletion deterministic even for
	// those partially-created resources.
	if err := m.deleteSessionSecrets(ctx, session.id); err != nil {
		errs = append(errs, fmt.Sprintf("session-secrets: %v", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("failed to delete resources: %s", strings.Join(errs, ", "))
	}

	return nil
}

// deleteSessionSecrets removes all Secrets carrying this session's identity label.
// Session-scoped Secret creators must set agentapi.proxy/session-id.
func (m *KubernetesSessionManager) deleteSessionSecrets(ctx context.Context, sessionID string) error {
	secrets, err := m.client.CoreV1().Secrets(m.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "agentapi.proxy/session-id=" + sessionID,
	})
	if err != nil {
		return fmt.Errorf("list session secrets: %w", err)
	}

	var errs []string
	for i := range secrets.Items {
		name := secrets.Items[i].Name
		if err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !errors.IsNotFound(err) {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("delete session secrets: %s", strings.Join(errs, ", "))
	}
	return nil
}

// cleanupSession removes a session from the internal map and releases its message subscribers.
func (m *KubernetesSessionManager) cleanupSession(id string) {
	m.mutex.Lock()
	delete(m.sessions, id)
	m.mutex.Unlock()
	// Close all per-session message subscribers to unblock any waiting long-poll handlers.
	// Called after releasing m.mutex to avoid holding two locks simultaneously.
	m.cleanupMessageSubs(id)
}

// buildLabelSelector builds a Kubernetes label selector string from entities.SessionFilter
// This allows filtering at the API level for better performance
func (m *KubernetesSessionManager) buildLabelSelector(filter entities.SessionFilter) string {
	// Base selector for agentapi sessions.
	// "!agentapi.proxy/stock" excludes Services that are still in stock state
	// (stock=true: unclaimed, stock=claiming: being adopted).  This prevents
	// other proxy replicas from restoring a stock/claiming Service with an empty
	// user-id during the adoption window, which would cause 403 errors and
	// sessions appearing/disappearing across replicas.
	selector := "app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session,!agentapi.proxy/stock"

	// Add UserID filter
	if filter.UserID != "" {
		selector += ",agentapi.proxy/user-id=" + sanitizeLabelValue(filter.UserID)
	}

	// Add Scope filter (only for team scope to maintain backward compatibility)
	// Note: scope=user is not added to LabelSelector because old sessions may not have
	// the scope label set. These sessions should be treated as user-scoped by default.
	// Go-level filtering handles scope=user cases properly via session.Scope() method.
	if filter.Scope == entities.ScopeTeam {
		selector += ",agentapi.proxy/scope=" + string(filter.Scope)
	}

	// Add TeamID filter using sha256 hash for consistent matching
	if filter.TeamID != "" {
		selector += ",agentapi.proxy/team-id-hash=" + hashTeamID(filter.TeamID)
	}

	for key, value := range filter.Tags {
		selector += ",agentapi.proxy/tag-" + sanitizeLabelKey(key) + "=" + sanitizeLabelValue(value)
	}

	return m.managerScopedSelector(selector)
}

// buildLabels creates standard labels for Kubernetes resources
func (m *KubernetesSessionManager) buildLabels(session *KubernetesSession) map[string]string {
	labels := map[string]string{
		"app.kubernetes.io/name":       "agentapi-session",
		"app.kubernetes.io/instance":   session.id,
		"app.kubernetes.io/managed-by": "agentapi-proxy",
		"agentapi.proxy/session-id":    session.id,
		"agentapi.proxy/user-id":       sanitizeLabelValue(session.Request().UserID),
	}
	if m.config != nil && m.config.SessionManager.ID != "" {
		labels["agentapi.proxy/session-manager-id"] = sanitizeLabelValue(m.config.SessionManager.ID)
	}
	if m.config != nil && m.config.SessionManager.Allocation.LeaseName != "" {
		labels["agentapi.proxy/session-manager-release"] = sanitizeLabelValue(m.config.SessionManager.Allocation.LeaseName)
	}

	// Add scope and team_id labels for filtering
	// Always set scope label (default to "user" if not specified)
	scope := session.Request().Scope
	if scope == "" {
		scope = entities.ScopeUser
	}
	labels["agentapi.proxy/scope"] = string(scope)
	if session.Request().TeamID != "" {
		// Use sha256 hash for team-id label to avoid sanitization issues with "/" in team IDs
		// The original team_id is stored in annotations for restoration
		labels["agentapi.proxy/team-id-hash"] = hashTeamID(session.Request().TeamID)
	}

	// Add tags as labels (sanitized for Kubernetes)
	for k, v := range session.Request().Tags {
		labelKey := fmt.Sprintf("agentapi.proxy/tag-%s", sanitizeLabelKey(k))
		labels[labelKey] = sanitizeLabelValue(v)
	}

	if session.isStock {
		labels["agentapi.proxy/stock"] = "true"
	}
	req := session.Request()
	// Sandbox (network filter) is always enabled
	labels["agentapi.proxy/capability-sandbox"] = "true"
	labels["agentapi.proxy/capability-dind"] = fmt.Sprintf("%t", req.Docker != nil && req.Docker.Enabled)
	if req.AgentType != "" {
		labels["agentapi.proxy/agent-type"] = sanitizeLabelValue(req.AgentType)
	}

	if identity := session.workloadIdentity; identity != nil {
		labels[workloadIdentityRevisionLabel] = identity.Revision
		labels[workloadIdentityProfileLabel] = identity.Profile
	}

	return labels
}

// managerScopedSelector confines inventory and cleanup operations to the
// session manager that created the resources. Managers without an ID retain
// the legacy namespace-wide behavior used by local, non-runner deployments.
func (m *KubernetesSessionManager) managerScopedSelector(selector string) string {
	if m.config == nil || m.config.SessionManager.ID == "" {
		return selector
	}
	return selector + ",agentapi.proxy/session-manager-id=" + sanitizeLabelValue(m.config.SessionManager.ID)
}

// buildEnvVars creates environment variables for the session pod
func (m *KubernetesSessionManager) buildEnvVars(session *KubernetesSession, req *entities.RunServerRequest) []corev1.EnvVar {
	envVars := []corev1.EnvVar{
		{Name: proxybinary.EnvName, Value: m.sessionBinaryPath()},
		{Name: "AGENTAPI_PORT", Value: fmt.Sprintf("%d", m.k8sConfig.BasePort)},
		{Name: "AGENTAPI_SESSION_ID", Value: session.id},
		// Provision settings replace AGENTAPI_SESSION_ID with the public parent
		// ID after a stock runner is claimed. Keep the local workload ID stable
		// for session-scoped calls back to this manager.
		{Name: "AGENTAPI_ALLOCATED_SESSION_ID", Value: session.id},
		{Name: "AGENTAPI_USER_ID", Value: req.UserID},
		{Name: "HOME", Value: "/home/agentapi"},
		// GitHub App PEM path (file is written by setup directly to container FS)
		{Name: "GITHUB_APP_PEM_PATH", Value: "/tmp/github-app/app.pem"},
	}

	// Add Claude Code telemetry configuration
	if m.k8sConfig.OtelCollectorEnabled {
		envVars = append(envVars,
			corev1.EnvVar{Name: "CLAUDE_CODE_ENABLE_TELEMETRY", Value: "1"},
			corev1.EnvVar{Name: "OTEL_METRICS_EXPORTER", Value: "prometheus"},
		)
	}

	// Add Team ID if in team scope
	if req.Scope == entities.ScopeTeam && req.TeamID != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "AGENTAPI_TEAM_ID", Value: req.TeamID})
	}

	// Add Agent Type if specified
	if req.AgentType != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "AGENTAPI_AGENT_TYPE", Value: req.AgentType})
	}

	proxyURL := m.k8sConfig.ProvisionerProxyURL
	if proxyURL == "" {
		proxyURL = fmt.Sprintf("http://control.%s.svc.cluster.local:8080", m.namespace)
	}
	localProxyURL := strings.TrimRight(m.config.SessionManager.LocalURL, "/")
	if localProxyURL == "" {
		localProxyURL = proxyURL
	}
	envVars = append(envVars,
		corev1.EnvVar{Name: "PROVISIONER_PROXY_URL", Value: proxyURL},
		corev1.EnvVar{Name: "PROVISIONER_LOCAL_PROXY_URL", Value: localProxyURL},
		corev1.EnvVar{Name: "SESSION_STATE_PROXY_URL", Value: proxyURL},
		corev1.EnvVar{Name: "PROVISIONER_TOKEN", Value: deriveSessionControlToken(m.k8sConfig.ProvisionerToken, session.id)},
		// Managed-file sync always calls the Session Manager's local control API,
		// including when commands/events are relayed from a remote parent.
		corev1.EnvVar{Name: "SESSION_CONTROL_TOKEN", Value: deriveSessionControlToken(m.k8sConfig.ProvisionerToken, session.id)},
		corev1.EnvVar{
			Name: "POD_NAME",
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
				FieldPath: "metadata.name",
			}},
		},
		corev1.EnvVar{
			Name: "POD_NAMESPACE",
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
				FieldPath: "metadata.namespace",
			}},
		},
	)
	if m.config.SessionPersistence.Backend == "volume" {
		envVars = append(envVars, corev1.EnvVar{Name: "AGENTAPI_SESSION_STATE_VOLUME_PATH", Value: "/home/agentapi/workdir/.agentapi/session-state.tar.zst"})
	}
	// Add CLAUDE_ARGS from request environment or proxy's environment
	claudeArgs := ""
	if req.Environment != nil {
		if v, ok := req.Environment["CLAUDE_ARGS"]; ok {
			claudeArgs = v
		}
	}
	if claudeArgs == "" && req.ProfileEnvironment != nil {
		claudeArgs = req.ProfileEnvironment["CLAUDE_ARGS"]
	}
	if claudeArgs == "" {
		claudeArgs = os.Getenv("CLAUDE_ARGS")
	}
	if claudeArgs != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "CLAUDE_ARGS", Value: claudeArgs})
	}

	// Add repository info if available
	if req.RepoInfo != nil {
		envVars = append(envVars,
			corev1.EnvVar{Name: "AGENTAPI_REPO_FULLNAME", Value: req.RepoInfo.FullName},
			corev1.EnvVar{Name: "AGENTAPI_CLONE_DIR", Value: "/home/agentapi/workdir/repo"},
		)
	}

	// Profile environment overrides team/user envFrom settings. Explicit request
	// values are merged last and remain highest priority.
	sessionEnv := make(map[string]string, len(req.ProfileEnvironment)+len(req.Environment))
	for k, v := range req.ProfileEnvironment {
		sessionEnv[k] = v
	}
	for k, v := range req.Environment {
		sessionEnv[k] = v
	}
	// Add the merged session environment (except CLAUDE_ARGS which is already handled).
	for k, v := range sessionEnv {
		if k != "CLAUDE_ARGS" {
			envVars = append(envVars, corev1.EnvVar{Name: k, Value: v})
		}
	}

	if req.AgentType == "pi" {
		envVars = ensurePiPodEnv(envVars)
	}

	// Add VAPID environment variables for push notifications
	vapidEnvVars := []string{"VAPID_PUBLIC_KEY", "VAPID_PRIVATE_KEY", "VAPID_CONTACT_EMAIL"}
	for _, envName := range vapidEnvVars {
		if value := os.Getenv(envName); value != "" {
			envVars = append(envVars, corev1.EnvVar{Name: envName, Value: value})
		}
	}

	// Add notification base URL so session pods can construct correct notification URLs
	if value := os.Getenv("NOTIFICATION_BASE_URL"); value != "" {
		envVars = append(envVars, corev1.EnvVar{Name: "NOTIFICATION_BASE_URL", Value: value})
	}

	if m.k8sConfig.CLIImage != "" {
		filtered := make([]corev1.EnvVar, 0, len(envVars))
		for _, env := range envVars {
			if env.Name != proxybinary.EnvName {
				filtered = append(filtered, env)
			}
		}
		envVars = append(filtered, corev1.EnvVar{Name: proxybinary.EnvName, Value: sessionCLIPath})
	}

	// Note: Bedrock settings are now loaded via envFrom from agent-env-{name} Secret
	// which is synced by CredentialsSecretSyncer when settings are updated via API

	return deduplicateEnvVars(envVars)
}

// deduplicateEnvVars preserves first-seen ordering while applying the last
// value for each name. Kubernetes accepts duplicate names, but container
// runtimes resolve them ambiguously and can select the wrong control plane.
func deduplicateEnvVars(envVars []corev1.EnvVar) []corev1.EnvVar {
	result := make([]corev1.EnvVar, 0, len(envVars))
	indexes := make(map[string]int, len(envVars))
	for _, envVar := range envVars {
		if index, ok := indexes[envVar.Name]; ok {
			result[index] = envVar
			continue
		}
		indexes[envVar.Name] = len(result)
		result = append(result, envVar)
	}
	return result
}

const (
	piInstallPreScript = `mkdir -p "$HOME/.pi/agent/npm"
test -f "$HOME/.pi/agent/npm/package.json" || printf '{"private":true,"dependencies":{}}\n' > "$HOME/.pi/agent/npm/package.json"
if [ -d "$HOME/.pi/agent/npm/node_modules/pi-mcp-adapter" ]; then
  echo "Pi extensions already installed, skipping install"
else
  NPM_SHIM_DIR="$(mktemp -d)"
  trap 'rm -rf "$NPM_SHIM_DIR"' EXIT
  cat > "$NPM_SHIM_DIR/npm" <<'EOF'
#!/bin/sh
set -e
prefix=""
packages=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    install) shift ;;
    --prefix) prefix="$2"; shift 2 ;;
    --legacy-peer-deps) shift ;;
    *) packages="$packages $1"; shift ;;
  esac
done
if [ -z "$prefix" ]; then prefix="$PWD"; fi
mkdir -p "$prefix"
test -f "$prefix/package.json" || printf '%s\n' '{"private":true,"dependencies":{}}' > "$prefix/package.json"
exec bun add --cwd "$prefix" $packages
EOF
  chmod +x "$NPM_SHIM_DIR/npm"
  if [ ! -d "$HOME/.pi/agent/npm/node_modules/pi-mcp-adapter" ]; then
    PATH="$NPM_SHIM_DIR:$PATH" pi install npm:pi-mcp-adapter
  fi
  rm -rf "$NPM_SHIM_DIR"
  trap - EXIT
fi`
)

func ensurePiPodEnv(envVars []corev1.EnvVar) []corev1.EnvVar {
	values := make(map[string]string, len(envVars))
	for _, envVar := range envVars {
		if envVar.ValueFrom == nil {
			values[envVar.Name] = envVar.Value
		}
	}

	if strings.TrimSpace(values["PI_ACP_PI_COMMAND"]) == "" {
		envVars = append(envVars, corev1.EnvVar{Name: "PI_ACP_PI_COMMAND", Value: "pi"})
	}

	return envVars
}

func ensurePiSettingsEnv(env map[string]string) {
	if env == nil {
		return
	}
	if strings.TrimSpace(env["PI_ACP_PI_COMMAND"]) == "" {
		env["PI_ACP_PI_COMMAND"] = "pi"
	}
}

// sanitizeLabelKey sanitizes a string to be used as a Kubernetes label key
func sanitizeLabelKey(s string) string {
	// Label keys must be 63 characters or less
	// Must start and end with alphanumeric character
	// Can contain dashes, underscores, dots, and alphanumerics
	re := regexp.MustCompile(`[^a-zA-Z0-9_.-]`)
	sanitized := re.ReplaceAllString(s, "-")
	if len(sanitized) > 63 {
		sanitized = sanitized[:63]
	}
	// Trim non-alphanumeric characters from start and end
	sanitized = strings.Trim(sanitized, "-_.")
	return sanitized
}

// hashTeamID creates a sha256 hash of the team ID for use as a Kubernetes label value
// This allows querying by team_id without sanitization issues (e.g., "/" in team IDs)
// The hash is truncated to 63 characters to fit within Kubernetes label value limits
func hashTeamID(teamID string) string {
	if teamID == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(teamID))
	hexHash := hex.EncodeToString(hash[:])
	// Truncate to 63 characters (Kubernetes label value limit)
	if len(hexHash) > 63 {
		hexHash = hexHash[:63]
	}
	return hexHash
}

// int64Ptr returns a pointer to an int64
func int64Ptr(i int64) *int64 {
	return &i
}

// boolPtr returns a pointer to a bool
func boolPtr(b bool) *bool {
	return &b
}

// isPVCEnabled returns whether PVC is enabled for session workdir
// Returns true by default if not explicitly set
func (m *KubernetesSessionManager) isPVCEnabled() bool {
	if m.config.SessionPersistence.Backend == "volume" {
		return true
	}
	if m.k8sConfig.PVCEnabled == nil {
		return true // Default to enabled
	}
	return *m.k8sConfig.PVCEnabled
}

// GetClient returns the Kubernetes client (used by subscription secret syncer)
func (m *KubernetesSessionManager) GetClient() kubernetes.Interface {
	return m.client
}

// GetNamespace returns the Kubernetes namespace (used by subscription secret syncer)
func (m *KubernetesSessionManager) GetNamespace() string {
	return m.namespace
}

func (m *KubernetesSessionManager) OperationalStatus(ctx context.Context, pools []string) (map[string]interface{}, error) {
	// Fetch every managed session service. Pool-scoped callers are filtered
	// below, while an unfiltered administrative inventory must also see direct
	// sessions which deliberately have no session-pool label.
	services, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session")})
	if err != nil {
		return nil, err
	}
	// The pool label is assigned to the runner Service when stock is created;
	// older and adopted Pod templates do not necessarily carry it. Join Pods to
	// Services by session ID instead of filtering Pods by pool.
	pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: m.managerScopedSelector("app.kubernetes.io/managed-by=agentapi-proxy,app.kubernetes.io/name=agentapi-session")})
	if err != nil {
		return nil, err
	}
	live := make(map[string]bool, len(pods.Items))
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			live[pod.Labels["agentapi.proxy/session-id"]] = true
		}
	}
	running, used := 0, 0
	runningIDs, usedIDs := make([]string, 0), make([]string, 0)
	allowedPools := make(map[string]bool, len(pools))
	for _, pool := range pools {
		allowedPools[pool] = true
	}
	for i := range services.Items {
		service := &services.Items[i]
		if len(allowedPools) > 0 && !allowedPools[service.Labels["agentapi.proxy/session-pool"]] {
			continue
		}
		id := service.Labels["agentapi.proxy/session-id"]
		if service.DeletionTimestamp != nil || !live[id] {
			continue
		}
		running++
		if id != "" {
			runningIDs = append(runningIDs, id)
		}
		if service.Labels["agentapi.proxy/stock"] != "true" {
			used++
			if id != "" {
				usedIDs = append(usedIDs, id)
			}
		}
	}
	sort.Strings(runningIDs)
	sort.Strings(usedIDs)
	version := "unknown"
	if m.config != nil && m.config.SessionManager.CurrentVersion != "" {
		version = m.config.SessionManager.CurrentVersion
	}
	return map[string]interface{}{"status": "online", "version": version, "running_runners": running, "used_runners": used, "running_runner_ids": runningIDs, "used_runner_ids": usedIDs}, nil
}

func (m *KubernetesSessionManager) OperationalLogs(ctx context.Context, runnerID, sessionID string, tail int) ([]string, string, error) {
	podName := strings.TrimSpace(os.Getenv("HOSTNAME"))
	container := "session-manager"
	if runnerID != "" {
		sessionID = runnerID
	}
	if sessionID != "" {
		pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: "agentapi.proxy/session-id=" + sessionID})
		if err != nil {
			return nil, "", err
		}
		if len(pods.Items) == 0 {
			return nil, "", fmt.Errorf("runner %s not found", sessionID)
		}
		podName, container = pods.Items[0].Name, "agentapi"
		if len(pods.Items[0].Spec.Containers) > 0 {
			container = pods.Items[0].Spec.Containers[0].Name
		}
	}
	if podName == "" {
		return nil, "", fmt.Errorf("pod name is unavailable")
	}
	count := int64(tail)
	stream, err := m.client.CoreV1().Pods(m.namespace).GetLogs(podName, &corev1.PodLogOptions{Container: container, TailLines: &count}).Stream(ctx)
	if err != nil {
		return nil, podName + "/" + container, err
	}
	defer func() { _ = stream.Close() }()
	data, err := io.ReadAll(io.LimitReader(stream, 2<<20))
	if err != nil {
		return nil, podName + "/" + container, err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	return lines, podName + "/" + container, nil
}

// SetSettingsRepository sets the settings repository for Bedrock configuration
func (m *KubernetesSessionManager) SetSettingsRepository(repo portrepos.SettingsRepository) {
	m.settingsRepo = repo
}

// SetSettingsSecretClient selects the application persistence store for raw
// settings patches, including the configured base Secret. The API settings
// builder has no workload client; its persistence client may be a KV adapter.
func (m *KubernetesSessionManager) SetSettingsSecretClient(client kubernetes.Interface, namespace string) {
	m.settingsSecretClient = client
	m.settingsSecretNamespace = namespace
}

// SetSlackTokenClient selects the application store holding Slack credentials.
// API-side settings builders have no runtime Kubernetes client; tokens must be
// resolved here before the complete provision settings are sent to a runner.
func (m *KubernetesSessionManager) SetSlackTokenClient(client kubernetes.Interface, namespace string) {
	m.slackTokenClient = client
	m.slackTokenNamespace = namespace
}

// SetTeamConfigRepository sets the team config repository for service account configuration
func (m *KubernetesSessionManager) SetTeamConfigRepository(repo portrepos.TeamConfigRepository) {
	m.teamConfigRepo = repo
}

// SetCredentialsRepository sets the credentials repository used to load managed
// credential files (Codex auth.json, Claude .credentials.json) from the
// application KV store when embedding files into session pods.
func (m *KubernetesSessionManager) SetCredentialsRepository(repo portrepos.CredentialsRepository) {
	m.credentialsRepo = repo
}

// SetUserFileRepository sets the application KV-backed repository used to load
// user-managed files when building session provision settings.
func (m *KubernetesSessionManager) SetUserFileRepository(repo portrepos.UserFileRepository) {
	m.userFileRepo = repo
}

// loadCredentialFiles retrieves the managed credential files for a credential
// owner. It reads from the credentials repository (backed by the application KV
// store, where the Codex device-auth flow and credentials API persist files) and
// merges in any legacy files that still exist only in the agentapi-agent-files-*
// Kubernetes Secret, so that pre-KV credentials are not lost during the
// transition. Files already present from the KV store take precedence.
func (m *KubernetesSessionManager) loadCredentialFiles(ctx context.Context, owner string) ([]sessionsettings.ManagedFile, string) {
	ctx = auth.CredentialRuntimeContext(ctx, owner)
	if !auth.CredentialGranted(ctx, owner, entities.PermissionCredentialsUse) {
		return nil, ""
	}
	secretName := fmt.Sprintf("agentapi-agent-files-%s", sanitizeLabelValue(owner))
	var files []sessionsettings.ManagedFile

	if m.credentialsRepo != nil {
		if creds, err := m.credentialsRepo.FindByName(ctx, owner); err == nil {
			files = append(files, creds.Files()...)
		}
	}

	if secret, err := m.client.CoreV1().Secrets(m.namespace).Get(ctx, secretName, metav1.GetOptions{}); err == nil && len(secret.Data) > 0 {
		if !auth.CredentialOwnerMatches(owner, secret.Annotations, secret.Labels) {
			return files, secretName
		}
		legacy := sessionsettings.SecretDataToFiles(secret.Data)
		if len(legacy) > 0 {
			seen := make(map[string]bool, len(files))
			for _, f := range files {
				seen[f.Path] = true
			}
			for _, f := range legacy {
				if !seen[f.Path] {
					files = append(files, f)
				}
			}
		}
	}

	return files, secretName
}

// SetSandboxPolicyRepository sets the sandbox policy repository for policy resolution at session creation.
func (m *KubernetesSessionManager) SetSandboxPolicyRepository(repo portrepos.SandboxPolicyRepository) {
	m.sandboxPolicyRepo = repo
}

// SetServiceAccountEnsurer sets the service account ensurer for team-scoped session creation
func (m *KubernetesSessionManager) SetServiceAccountEnsurer(ensurer ServiceAccountEnsurer) {
	m.serviceAccountEnsurer = ensurer
}

// SetPersonalAPIKeyLoader wires in the auth-layer loader so that personal API
// keys created on-the-fly in buildSessionSettings are immediately available for
// authentication (without requiring a proxy restart to re-run bootstrap).
func (m *KubernetesSessionManager) SetPersonalAPIKeyLoader(loader PersonalAPIKeyLoader) {
	m.personalAPIKeyLoader = loader
}

// AddSessionDeletedHandler registers a handler that is invoked when a session is deleted,
// before its Kubernetes resources are removed. Multiple handlers can be registered and
// they are called in registration order.
func (m *KubernetesSessionManager) AddSessionDeletedHandler(handler SessionDeletedHandler) {
	m.handlersMutex.Lock()
	defer m.handlersMutex.Unlock()
	m.onSessionDeletedHandlers = append(m.onSessionDeletedHandlers, handler)
}

// broadcastStatusChangeLocal broadcasts a SessionStatusEvent to all local
// (in-process) SSE subscribers without publishing to Redis.
// Called by consumeStatusEvents when replaying a cross-pod event so the event
// reaches local SSE clients without causing a Redis re-publish loop.
func (m *KubernetesSessionManager) broadcastStatusChangeLocal(sessionID, status string, updatedAt time.Time) {
	evt := SessionStatusEvent{
		SessionID: sessionID,
		Status:    status,
		Timestamp: updatedAt,
	}
	m.globalSubsMu.Lock()
	log.Printf("[SSE_BROADCAST] session=%s status=%s subscribers=%d (cross-pod relay)", sessionID, status, len(m.globalSubs))
	for _, ch := range m.globalSubs {
		select {
		case ch <- evt:
		default:
		}
	}
	m.globalSubsMu.Unlock()

}

// broadcastStatusChange broadcasts a SessionStatusEvent to all active proxy-wide subscribers.
// It is registered as the statusChangeCallback on each KubernetesSession.
// Non-blocking: slow subscribers are skipped to avoid stalling SetStatus.
// When a StatusEventRepository is configured it also persists the status and
// publishes an event for other pods to pick up.
func (m *KubernetesSessionManager) broadcastStatusChange(sessionID, status string, updatedAt time.Time) {
	evt := SessionStatusEvent{
		SessionID: sessionID,
		Status:    status,
		Timestamp: updatedAt,
	}
	m.globalSubsMu.Lock()
	log.Printf("[SSE_BROADCAST] session=%s status=%s subscribers=%d", sessionID, status, len(m.globalSubs))
	for _, ch := range m.globalSubs {
		select {
		case ch <- evt:
		default:
			// subscriber channel is full; drop to avoid blocking the caller
		}
	}
	m.globalSubsMu.Unlock()

	// Persist and publish to Redis so other pods are notified.
	if m.statusEventRepo != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		accepted, err := m.statusEventRepo.SetStatus(ctx, sessionID, status, m.podID, updatedAt)
		if err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to persist status to Redis session=%s: %v", sessionID, err)
			return
		}
		if !accepted {
			log.Printf("[K8S_SESSION] Skipping stale status publication session=%s status=%s updated_at=%s", sessionID, status, updatedAt)
			return
		}
		crossEvt := portrepos.StatusChangeEvent{
			SessionID: sessionID,
			Status:    status,
			UpdatedAt: updatedAt,
			PodID:     m.podID,
		}
		if err := m.statusEventRepo.PublishStatusChange(ctx, crossEvt); err != nil {
			log.Printf("[K8S_SESSION] Warning: failed to publish status to Redis session=%s: %v", sessionID, err)
		}
	}

}

// broadcastMessageUpdate notifies all active per-session subscribers that a message_update
// event was received from the agentapi backend for the given session.
// Also updates the session's lastMessageAt so late-arriving pollers can detect the update.
// Non-blocking: slow subscribers are skipped to avoid stalling the SSE reader goroutine.
func (m *KubernetesSessionManager) broadcastMessageUpdate(sessionID string) {
	now := time.Now()
	m.mutex.RLock()
	session, exists := m.sessions[sessionID]
	m.mutex.RUnlock()
	if exists {
		session.SetLastMessageAt(now)
	}

	evt := SessionMessageEvent{SessionID: sessionID, Timestamp: now}
	m.messageSubsMu.Lock()
	defer m.messageSubsMu.Unlock()
	subs, ok := m.messageSubs[sessionID]
	if !ok {
		return
	}
	log.Printf("[MSG_BROADCAST] session=%s subscribers=%d", sessionID, len(subs))
	for _, ch := range subs {
		select {
		case ch <- evt:
		default:
			// subscriber channel is full; drop to avoid blocking the caller
		}
	}
}

// SubscribeMessageEvents registers a new per-session subscriber for message_update events.
// Returns a channel that receives SessionMessageEvent values whenever the agentapi backend
// for the given session emits a message_update event, and a cancel func that must be called
// to unsubscribe (closes the channel).
func (m *KubernetesSessionManager) SubscribeMessageEvents(sessionID string) (<-chan SessionMessageEvent, func()) {
	m.messageSubsMu.Lock()
	defer m.messageSubsMu.Unlock()
	if _, ok := m.messageSubs[sessionID]; !ok {
		m.messageSubs[sessionID] = make(map[uint64]chan SessionMessageEvent)
	}
	id := m.nextMessageSubID
	m.nextMessageSubID++
	ch := make(chan SessionMessageEvent, 32)
	m.messageSubs[sessionID][id] = ch
	cancel := func() {
		m.messageSubsMu.Lock()
		defer m.messageSubsMu.Unlock()
		if subs, ok := m.messageSubs[sessionID]; ok {
			if c, ok := subs[id]; ok {
				close(c)
				delete(subs, id)
			}
			if len(subs) == 0 {
				delete(m.messageSubs, sessionID)
			}
		}
	}
	return ch, cancel
}

// cleanupMessageSubs closes all active message subscribers for a session and removes them.
// Called during session deletion to prevent goroutine leaks.
func (m *KubernetesSessionManager) cleanupMessageSubs(sessionID string) {
	m.messageSubsMu.Lock()
	defer m.messageSubsMu.Unlock()
	if subs, ok := m.messageSubs[sessionID]; ok {
		for _, ch := range subs {
			close(ch)
		}
		delete(m.messageSubs, sessionID)
	}
}

// SubscribeStatusEvents registers a new proxy-wide subscriber for session status changes.
// Returns a channel that receives SessionStatusEvent values whenever any session's status
// changes, and a cancel func that must be called to unsubscribe (closes the channel).
func (m *KubernetesSessionManager) SubscribeStatusEvents() (<-chan SessionStatusEvent, func()) {
	m.globalSubsMu.Lock()
	defer m.globalSubsMu.Unlock()
	id := m.nextGlobalSubID
	m.nextGlobalSubID++
	ch := make(chan SessionStatusEvent, 32)
	m.globalSubs[id] = ch
	cancel := func() {
		m.globalSubsMu.Lock()
		defer m.globalSubsMu.Unlock()
		if ch, ok := m.globalSubs[id]; ok {
			close(ch)
			delete(m.globalSubs, id)
		}
	}
	return ch, cancel
}

func herdrResponseHasRunningTerminal(client *http.Client, req *http.Request) (bool, bool) {
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	var result struct {
		Result struct {
			Terminals []struct {
				State  string            `json:"state"`
				Labels map[string]string `json:"labels"`
				Status *struct {
					State string `json:"state"`
				} `json:"status"`
			} `json:"terminals"`
		} `json:"result"`
	}
	if json.NewDecoder(resp.Body).Decode(&result) != nil {
		return false, false
	}
	for _, terminal := range result.Result.Terminals {
		if terminal.Labels["ccplant.system"] == "notification-bridge" {
			continue
		}
		if terminal.State != "" && terminal.State != "live" {
			continue
		}
		if terminal.Status == nil || terminal.Status.State == "working" || terminal.Status.State == "blocked" {
			return true, true
		}
	}
	return false, true
}

func applyAgentRuntimeStatus(session *KubernetesSession, status string) {
	switch status {
	case "running":
		session.SetStatus("running")
		log.Printf("[AGENT_STATUS] Session %s is now running", session.id)
	case "stable":
		session.SetStatus("active")
		log.Printf("[AGENT_STATUS] Session %s is now stable (active)", session.id)
	}
}

// SetPersonalAPIKeyRepository sets the personal API key repository
func (m *KubernetesSessionManager) SetPersonalAPIKeyRepository(repo portrepos.PersonalAPIKeyRepository) {
	m.personalAPIKeyRepo = repo
}

// GetPersonalAPIKeyRepository returns the personal API key repository
func (m *KubernetesSessionManager) GetPersonalAPIKeyRepository() portrepos.PersonalAPIKeyRepository {
	return m.personalAPIKeyRepo
}

// getSessionStatusFromDeployment determines session status from Deployment state
func (m *KubernetesSessionManager) getSessionStatusFromDeployment(ctx context.Context, sessionID string) string {
	deploymentName := fmt.Sprintf("agentapi-session-%s", sessionID)
	if !m.isPVCEnabled() {
		pod, err := m.client.CoreV1().Pods(m.namespace).Get(
			ctx, deploymentName, metav1.GetOptions{})
		if err != nil {
			if errors.IsNotFound(err) {
				return "stopped"
			}
			return "unknown"
		}
		if isPodReady(pod) {
			return "active"
		}
		if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			return "stopped"
		}
		return "starting"
	}

	deployment, err := m.client.AppsV1().Deployments(m.namespace).Get(
		ctx, deploymentName, metav1.GetOptions{})

	if err != nil {
		if errors.IsNotFound(err) {
			return "stopped"
		}
		return "unknown"
	}

	if deployment.Status.ReadyReplicas > 0 {
		return "active"
	}
	if deployment.Status.Replicas > 0 {
		return "starting"
	}
	return "unhealthy"
}

func (m *KubernetesSessionManager) isSessionWorkloadReady(ctx context.Context, session *KubernetesSession) (bool, error) {
	if m.isPVCEnabled() {
		deployment, err := m.client.AppsV1().Deployments(m.namespace).Get(ctx, session.DeploymentName(), metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if deployment.Status.ReadyReplicas > 0 {
			return true, nil
		}

		// Deployment status can lag behind the Pod status while a node or the
		// deployment controller is briefly unavailable. Stock adoption only needs
		// the provisioner and sidecars in the selected Pod to be ready, so consult
		// the Pod directly before continuing to wait. This also keeps the stock
		// creation request within the session-manager client's timeout.
		pods, err := m.client.CoreV1().Pods(m.namespace).List(ctx, metav1.ListOptions{
			LabelSelector: "agentapi.proxy/session-id=" + session.ID(),
		})
		if err != nil {
			return false, err
		}
		for i := range pods.Items {
			if pods.Items[i].DeletionTimestamp == nil && isPodReady(&pods.Items[i]) {
				return true, nil
			}
		}
		return false, nil
	}

	pod, err := m.client.CoreV1().Pods(m.namespace).Get(ctx, session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	return isPodReady(pod), nil
}

func (m *KubernetesSessionManager) waitForSessionWorkloadReady(ctx context.Context, session *KubernetesSession) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		ready, err := m.isSessionWorkloadReady(ctx, session)
		if err == nil && ready {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func isPodReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// buildExecutorVolumeMounts returns the deliberately small filesystem view used
// by model-generated shell commands. Agent configuration, credentials, Docker
// auth, session settings, and persisted agent homes remain main-container-only.
func (m *KubernetesSessionManager) buildExecutorVolumeMounts() []corev1.VolumeMount {
	return []corev1.VolumeMount{
		{Name: "workdir", MountPath: "/home/agentapi/workdir/repo", SubPath: "repo"},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.codex", SubPath: "codex"},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.claude", SubPath: "claude"},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.claude.json", SubPath: "claude.json", ReadOnly: true},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.docker", SubPath: "docker"},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.config/gcloud", SubPath: "gcloud"},
		{Name: "executor-private-home", MountPath: "/home/agentapi/.ccplant", SubPath: "ccplant"},
	}
}

// buildMainContainerVolumeMounts builds the volume mounts for the main container
func (m *KubernetesSessionManager) buildMainContainerVolumeMounts(session *KubernetesSession, req *entities.RunServerRequest) []corev1.VolumeMount {
	volumeMounts := []corev1.VolumeMount{
		{
			Name:      "workdir",
			MountPath: "/home/agentapi/workdir",
		},
		// dot-claude EmptyDir – used by main container for Claude Code settings
		{
			Name:      "dot-claude",
			MountPath: "/home/agentapi/.claude",
		},
		{
			Name:      "dot-docker",
			MountPath: "/home/agentapi/.docker",
		},
		// notification subscriptions source – read by setup on startup
		{
			Name:      "notification-subscriptions-source",
			MountPath: "/notification-subscriptions-source",
			ReadOnly:  true,
		},
	}
	if m.config.SessionPersistence.Backend == "volume" {
		volumeMounts = append(volumeMounts,
			corev1.VolumeMount{Name: "workdir", MountPath: "/home/agentapi/.claude/projects", SubPath: ".agentapi/persistent-home/claude-projects"},
			corev1.VolumeMount{Name: "workdir", MountPath: "/home/agentapi/.codex", SubPath: ".agentapi/persistent-home/codex"},
			corev1.VolumeMount{Name: "workdir", MountPath: "/home/agentapi/.pi/agent/sessions", SubPath: ".agentapi/persistent-home/pi-sessions"},
			corev1.VolumeMount{Name: "workdir", MountPath: "/home/agentapi/.local/state/herdr-core", SubPath: ".agentapi/persistent-home/herdr-core"},
		)
	}

	// session-settings Secret – optional mount for Pod restart auto-provisioning.
	volumeMounts = append(volumeMounts, corev1.VolumeMount{
		Name:      "session-settings",
		MountPath: "/session-settings",
		ReadOnly:  true,
	})
	for index, storage := range req.Storages {
		if storage.Managed {
			continue
		}
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name: storageVolumeName(index), MountPath: storage.MountPath, ReadOnly: storage.ReadOnly,
		})
	}

	if m.sciaSessionSidecarEnabled(req) {
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      "scia-mitm-ca",
			MountPath: "/etc/scia/mitm",
			ReadOnly:  true,
		})
	}

	return volumeMounts
}

func storageVolumeName(index int) string { return fmt.Sprintf("shared-storage-%d", index) }

// restoreSessionFromService restores a session from Kubernetes Service
// This is used to recover sessions after agentapi-proxy restart
func (m *KubernetesSessionManager) restoreSessionFromService(restoreCtx context.Context, svc *corev1.Service) *KubernetesSession {
	sessionID := svc.Labels["agentapi.proxy/session-id"]
	userID := svc.Labels["agentapi.proxy/user-id"]

	// Restore tags from labels
	tags := make(map[string]string)
	for k, v := range svc.Labels {
		if strings.HasPrefix(k, "agentapi.proxy/tag-") {
			tagKey := strings.TrimPrefix(k, "agentapi.proxy/tag-")
			tags[tagKey] = v
		}
	}

	// Restore scope from labels
	scope := entities.ResourceScope(svc.Labels["agentapi.proxy/scope"])
	if scope == "" {
		scope = entities.ScopeUser // Default to user scope for backward compatibility
	}
	// Restore team_id from annotations (original unsanitized value)
	// Labels contain only the hash for querying purposes
	teamID := svc.Annotations["agentapi.proxy/team-id"]

	// Restore initial message: prefer Service annotation (written at creation, immediately
	// available across all proxy replicas) and fall back to the settings Secret (written
	// asynchronously after provisioning completes).
	initialMessage := svc.Annotations["agentapi.proxy/initial-message"]
	if initialMessage == "" {
		initialMessage = m.getInitialMessageFromSecret(restoreCtx, svc.Name)
	}
	sessionMeta := m.getSessionMetaFromSecret(restoreCtx, svc.Name)

	// Extract teams from session meta if available.
	var teams []string
	if sessionMeta != nil {
		teams = sessionMeta.Teams
	}

	// Parse created-at from annotations
	createdAt := time.Now()
	if createdAtStr, ok := svc.Annotations["agentapi.proxy/created-at"]; ok {
		if parsed, err := time.Parse(time.RFC3339, createdAtStr); err == nil {
			createdAt = parsed
		}
	}

	// Parse updated-at from annotations
	updatedAt := createdAt // Default to createdAt if not set
	if updatedAtStr, ok := svc.Annotations["agentapi.proxy/updated-at"]; ok {
		if parsed, err := time.Parse(time.RFC3339, updatedAtStr); err == nil {
			updatedAt = parsed
		}
	}

	// Parse last-message-at from annotations.
	lastMessageAt := createdAt // Default to createdAt if not set
	if v, ok := svc.Annotations["agentapi.proxy/last-message-at"]; ok && v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			lastMessageAt = parsed
		}
	}

	// Extract service port
	servicePort := m.k8sConfig.BasePort
	if len(svc.Spec.Ports) > 0 {
		servicePort = int(svc.Spec.Ports[0].Port)
	}

	ctx, cancel := context.WithCancel(context.Background())

	// Parse session-ttl annotation if present
	sessionTTL := svc.Annotations["agentapi.proxy/session-ttl"]
	agentType := restoreAgentTypeFromService(svc)

	// Create session using constructor
	session := NewKubernetesSession(
		sessionID,
		&entities.RunServerRequest{
			UserID:         userID,
			Tags:           tags,
			Scope:          scope,
			TeamID:         teamID,
			InitialMessage: initialMessage,
			Teams:          teams,
			SessionTTL:     sessionTTL,
			AgentType:      agentType,
		},
		fmt.Sprintf("agentapi-session-%s", sessionID),
		svc.Name,
		fmt.Sprintf("agentapi-session-%s-pvc", sessionID),
		m.namespace,
		servicePort,
		cancel,
		nil, // No webhook payload for restored sessions
	)
	if revision := svc.Labels[workloadIdentityRevisionLabel]; revision != "" {
		session.workloadIdentity = &coreRunner.WorkloadIdentityRunner{Profile: svc.Labels[workloadIdentityProfileLabel], Revision: revision}
	}
	if sessionMeta != nil {
		restoredSettings := &sessionsettings.SessionSettings{Session: *sessionMeta}
		session.Request().ProvisionSettings = restoredSettings
		session.SetProvisionSettings(restoredSettings)
	}
	// Set restored values
	session.SetStartedAt(createdAt)
	session.SetUpdatedAt(updatedAt)
	session.SetLastMessageAt(lastMessageAt)
	status := m.getSessionStatusFromDeployment(restoreCtx, sessionID)
	if restoreCtx.Err() != nil {
		cancel()
		return nil
	}
	if svc.Annotations[sessionSuspendedAtAnnotation] != "" {
		status = "suspended"
	}
	// Preserve the persisted transition time. SetStatus would stamp the restore
	// time and make this workload snapshot look newer than a Redis runtime event.
	session.SetStatusSilentAt(status, updatedAt)
	session.SetDescription(initialMessage) // Cache initial message as description
	session.SetAnnotations(sessionAnnotationsFromMap(svc.Annotations))

	// Register proxy-wide status change broadcaster
	session.statusChangeCallback = m.broadcastStatusChange

	// Add to memory map
	m.mutex.Lock()
	m.sessions[sessionID] = session
	m.mutex.Unlock()

	// Start watching deployment health and agentapi runtime status.
	m.startWorkloadStatusWatchers(ctx, session)
	go m.scheduleSuspendWhenRestoredWorkloadReady(session)

	log.Printf("[K8S_SESSION] Restored session %s from Service", sessionID)

	return session
}

// restoreSessionFromServiceWithWorkload restores a session from Kubernetes Service
// using a pre-fetched workload to avoid additional API calls.
func (m *KubernetesSessionManager) restoreSessionFromServiceWithWorkload(svc *corev1.Service, deployment *appsv1.Deployment, pod *corev1.Pod) *KubernetesSession {
	sessionID := svc.Labels["agentapi.proxy/session-id"]
	userID := svc.Labels["agentapi.proxy/user-id"]

	// Restore tags from labels
	tags := make(map[string]string)
	for k, v := range svc.Labels {
		if strings.HasPrefix(k, "agentapi.proxy/tag-") {
			tagKey := strings.TrimPrefix(k, "agentapi.proxy/tag-")
			tags[tagKey] = v
		}
	}

	// Restore scope from labels
	scope := entities.ResourceScope(svc.Labels["agentapi.proxy/scope"])
	if scope == "" {
		scope = entities.ScopeUser // Default to user scope for backward compatibility
	}
	// Restore team_id from annotations (original unsanitized value)
	// Labels contain only the hash for querying purposes
	teamID := svc.Annotations["agentapi.proxy/team-id"]

	// Restore initial message: prefer Service annotation (written at creation, immediately
	// available across all proxy replicas) and fall back to the settings Secret (written
	// asynchronously after provisioning completes).
	restoreCtx := context.Background()
	initialMessage := svc.Annotations["agentapi.proxy/initial-message"]
	if initialMessage == "" {
		initialMessage = m.getInitialMessageFromSecret(restoreCtx, svc.Name)
	}
	sessionMeta := m.getSessionMetaFromSecret(restoreCtx, svc.Name)

	// Extract teams from session meta if available.
	var teams []string
	if sessionMeta != nil {
		teams = sessionMeta.Teams
	}

	// Parse created-at from annotations
	createdAt := time.Now()
	if createdAtStr, ok := svc.Annotations["agentapi.proxy/created-at"]; ok {
		if parsed, err := time.Parse(time.RFC3339, createdAtStr); err == nil {
			createdAt = parsed
		}
	}

	// Parse updated-at from annotations
	updatedAt := createdAt // Default to createdAt if not set
	if updatedAtStr, ok := svc.Annotations["agentapi.proxy/updated-at"]; ok {
		if parsed, err := time.Parse(time.RFC3339, updatedAtStr); err == nil {
			updatedAt = parsed
		}
	}

	// Parse last-message-at from annotations.
	lastMessageAt := createdAt // Default to createdAt if not set
	if v, ok := svc.Annotations["agentapi.proxy/last-message-at"]; ok && v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			lastMessageAt = parsed
		}
	}

	// Extract service port
	servicePort := m.k8sConfig.BasePort
	if len(svc.Spec.Ports) > 0 {
		servicePort = int(svc.Spec.Ports[0].Port)
	}

	ctx, cancel := context.WithCancel(context.Background())

	// Parse session-ttl annotation if present
	sessionTTL := svc.Annotations["agentapi.proxy/session-ttl"]
	agentType := restoreAgentTypeFromService(svc)

	// Create session using constructor
	session := NewKubernetesSession(
		sessionID,
		&entities.RunServerRequest{
			UserID:         userID,
			Tags:           tags,
			Scope:          scope,
			TeamID:         teamID,
			InitialMessage: initialMessage,
			Teams:          teams,
			SessionTTL:     sessionTTL,
			AgentType:      agentType,
		},
		fmt.Sprintf("agentapi-session-%s", sessionID),
		svc.Name,
		fmt.Sprintf("agentapi-session-%s-pvc", sessionID),
		m.namespace,
		servicePort,
		cancel,
		nil, // No webhook payload for restored sessions
	)
	if revision := svc.Labels[workloadIdentityRevisionLabel]; revision != "" {
		session.workloadIdentity = &coreRunner.WorkloadIdentityRunner{Profile: svc.Labels[workloadIdentityProfileLabel], Revision: revision}
	}
	if sessionMeta != nil {
		restoredSettings := &sessionsettings.SessionSettings{Session: *sessionMeta}
		session.Request().ProvisionSettings = restoredSettings
		session.SetProvisionSettings(restoredSettings)
	}
	// Set restored values
	session.SetStartedAt(createdAt)
	session.SetUpdatedAt(updatedAt)
	session.SetLastMessageAt(lastMessageAt)
	status := m.getStatusFromWorkloadObject(deployment, pod)
	if svc.Annotations[sessionSuspendedAtAnnotation] != "" && deployment == nil && pod == nil {
		status = "suspended"
	}
	// Preserve the persisted transition time; see restoreSessionFromService.
	session.SetStatusSilentAt(status, updatedAt)
	session.SetDescription(initialMessage) // Cache initial message as description
	session.SetAnnotations(sessionAnnotationsFromMap(svc.Annotations))

	// Register proxy-wide status change broadcaster
	session.statusChangeCallback = m.broadcastStatusChange

	// Add to memory map
	m.mutex.Lock()
	m.sessions[sessionID] = session
	m.mutex.Unlock()

	// Start watching workload health and agentapi runtime status.
	if status != "suspended" {
		m.startWorkloadStatusWatchers(ctx, session)
		go m.scheduleSuspendWhenRestoredWorkloadReady(session)
	}

	log.Printf("[K8S_SESSION] Restored session %s from Service (with pre-fetched workload)", sessionID)

	return session
}

// getStatusFromWorkloadObject determines session status from a pre-fetched workload object.
func (m *KubernetesSessionManager) getStatusFromWorkloadObject(deployment *appsv1.Deployment, pod *corev1.Pod) string {
	if !m.isPVCEnabled() {
		if pod == nil {
			return "stopped"
		}
		if isPodReady(pod) {
			return "active"
		}
		if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			return "stopped"
		}
		return "starting"
	}

	if deployment == nil {
		return "stopped"
	}

	if deployment.Status.ReadyReplicas > 0 {
		return "active"
	}
	if deployment.Status.Replicas > 0 {
		return "starting"
	}
	return "unhealthy"
}

// ensureOtelcolConfigMap creates or updates the OpenTelemetry Collector ConfigMap
func (m *KubernetesSessionManager) ensureOtelcolConfigMap(ctx context.Context) error {
	if !m.k8sConfig.OtelCollectorEnabled {
		return nil
	}

	configMapName := "otelcol-config"
	scrapeInterval := "15s"
	if m.k8sConfig.OtelCollectorScrapeInterval != "" {
		scrapeInterval = m.k8sConfig.OtelCollectorScrapeInterval
	}
	claudeCodePort := 9464
	if m.k8sConfig.OtelCollectorClaudeCodePort > 0 {
		claudeCodePort = m.k8sConfig.OtelCollectorClaudeCodePort
	}
	exporterPort := 9090
	if m.k8sConfig.OtelCollectorExporterPort > 0 {
		exporterPort = m.k8sConfig.OtelCollectorExporterPort
	}

	otelConfig := fmt.Sprintf(`receivers:
  prometheus:
    config:
      scrape_configs:
        - job_name: 'claude-code'
          scrape_interval: %s
          static_configs:
            - targets: ['localhost:%d']

processors:
  resource:
    attributes:
      - key: user_id
        action: delete
      - key: session_id
        action: delete
  transform:
    error_mode: ignore
    metric_statements:
      - context: datapoint
        statements:
          # Rename claude-code's native labels
          - set(attributes["claude_user_id"], attributes["user_id"]) where attributes["user_id"] != nil
          - set(attributes["claude_session_id"], attributes["session_id"]) where attributes["session_id"] != nil
          - delete_key(attributes, "user_id")
          - delete_key(attributes, "session_id")
          # Remove user_email label to prevent it from being scraped by Prometheus
          - delete_key(attributes, "user_email")
          # Add agentapi labels
          - set(attributes["agentapi_session_id"], "${env:SESSION_ID}")
          - set(attributes["agentapi_user_id"], "${env:USER_ID}")
          - set(attributes["agentapi_team_id"], "${env:TEAM_ID}")
          - set(attributes["agentapi_schedule_id"], "${env:SCHEDULE_ID}")
          - set(attributes["agentapi_webhook_id"], "${env:WEBHOOK_ID}")
          - set(attributes["agentapi_agent_type"], "${env:AGENT_TYPE}")

exporters:
  prometheus:
    endpoint: "0.0.0.0:%d"
    resource_to_telemetry_conversion:
      enabled: false

service:
  pipelines:
    metrics:
      receivers: [prometheus]
      processors: [resource, transform]
      exporters: [prometheus]`, scrapeInterval, claudeCodePort, exporterPort)

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configMapName,
			Namespace: m.namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":       "otelcol",
				"app.kubernetes.io/managed-by": "agentapi-proxy",
				"app.kubernetes.io/component":  "telemetry",
			},
		},
		Data: map[string]string{
			"otel-collector-config.yaml": otelConfig,
		},
	}

	// Try to get existing ConfigMap
	existingCM, err := m.client.CoreV1().ConfigMaps(m.namespace).Get(ctx, configMapName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			// Create new ConfigMap
			_, err = m.client.CoreV1().ConfigMaps(m.namespace).Create(ctx, configMap, metav1.CreateOptions{})
			if err != nil {
				return fmt.Errorf("failed to create otelcol ConfigMap: %w", err)
			}
			log.Printf("[K8S_SESSION] Created otelcol ConfigMap: %s", configMapName)
			return nil
		}
		return fmt.Errorf("failed to get otelcol ConfigMap: %w", err)
	}

	// Update existing ConfigMap
	existingCM.Data = configMap.Data
	existingCM.Labels = configMap.Labels
	_, err = m.client.CoreV1().ConfigMaps(m.namespace).Update(ctx, existingCM, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update otelcol ConfigMap: %w", err)
	}
	log.Printf("[K8S_SESSION] Updated otelcol ConfigMap: %s", configMapName)
	return nil
}

// buildServicePorts builds the service ports for the session
func (m *KubernetesSessionManager) buildServicePorts(_ *KubernetesSession) []corev1.ServicePort {
	var ports []corev1.ServicePort

	// Add metrics port if otelcol is enabled
	if m.k8sConfig.OtelCollectorEnabled {
		exporterPort := 9090
		if m.k8sConfig.OtelCollectorExporterPort > 0 {
			exporterPort = m.k8sConfig.OtelCollectorExporterPort
		}
		ports = append(ports, corev1.ServicePort{
			Name:       "metrics",
			Port:       int32(exporterPort),
			TargetPort: intstr.FromInt(exporterPort),
			Protocol:   corev1.ProtocolTCP,
		})
	}

	return ports
}

const (
	sessionAnnotationACPArchived = "agentapi.proxy/session-annotation-acp-archived"
	sessionAnnotationPRURL       = "agentapi.proxy/session-annotation-pr-url"
	sessionAnnotationIssueURL    = "agentapi.proxy/session-annotation-issue-url"
	sessionAnnotationDescription = "agentapi.proxy/session-annotation-description"
	sessionAnnotationRunningTask = "agentapi.proxy/session-annotation-running-task"
)

func sessionAnnotationsFromMap(annotations map[string]string) entities.SessionAnnotations {
	if annotations == nil {
		return entities.SessionAnnotations{}
	}
	return entities.SessionAnnotations{
		ACPArchived: annotations[sessionAnnotationACPArchived] == "true",
		PRURL:       annotations[sessionAnnotationPRURL],
		IssueURL:    annotations[sessionAnnotationIssueURL],
		Description: annotations[sessionAnnotationDescription],
		RunningTask: annotations[sessionAnnotationRunningTask],
	}
}

func applySessionAnnotationPatch(current entities.SessionAnnotations, patch entities.UpdateSessionAnnotationsRequest) entities.SessionAnnotations {
	if patch.ACPArchived != nil {
		current.ACPArchived = *patch.ACPArchived
	}
	if patch.PRURL != nil {
		current.PRURL = *patch.PRURL
	}
	if patch.IssueURL != nil {
		current.IssueURL = *patch.IssueURL
	}
	if patch.Description != nil {
		current.Description = *patch.Description
	}
	if patch.RunningTask != nil {
		current.RunningTask = *patch.RunningTask
	}
	return current
}

func setSessionAnnotationValue(annotations map[string]string, key, value string) {
	if value == "" {
		delete(annotations, key)
		return
	}
	annotations[key] = value
}

// UpdateSessionAnnotations updates user-managed annotations on a session's Service.
func (m *KubernetesSessionManager) UpdateSessionAnnotations(ctx context.Context, sessionID string, patch entities.UpdateSessionAnnotationsRequest) (entities.SessionAnnotations, error) {
	session := m.GetSession(sessionID)
	if session == nil {
		return entities.SessionAnnotations{}, fmt.Errorf("session not found: %s", sessionID)
	}

	ks, ok := session.(*KubernetesSession)
	if !ok {
		return entities.SessionAnnotations{}, fmt.Errorf("session is not a KubernetesSession")
	}

	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	if err != nil {
		return entities.SessionAnnotations{}, fmt.Errorf("failed to get service: %w", err)
	}
	if svc.Annotations == nil {
		svc.Annotations = make(map[string]string)
	}

	updated := applySessionAnnotationPatch(sessionAnnotationsFromMap(svc.Annotations), patch)
	if updated.ACPArchived {
		svc.Annotations[sessionAnnotationACPArchived] = "true"
	} else {
		delete(svc.Annotations, sessionAnnotationACPArchived)
	}
	setSessionAnnotationValue(svc.Annotations, sessionAnnotationPRURL, updated.PRURL)
	setSessionAnnotationValue(svc.Annotations, sessionAnnotationIssueURL, updated.IssueURL)
	setSessionAnnotationValue(svc.Annotations, sessionAnnotationDescription, updated.Description)
	setSessionAnnotationValue(svc.Annotations, sessionAnnotationRunningTask, updated.RunningTask)

	if _, err := m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
		return entities.SessionAnnotations{}, fmt.Errorf("failed to update service annotations: %w", err)
	}

	ks.SetAnnotations(updated)
	if m.sessionListCacheRepo != nil {
		if err := m.sessionListCacheRepo.InvalidateSessionListCache(ctx, m.namespace); err != nil {
			log.Printf("[SESSION] Failed to invalidate session list cache after annotation update for %s: %v", sessionID, err)
		}
	}
	return updated, nil
}

// UpdateServiceAnnotation updates a specific annotation on a session's Service
func (m *KubernetesSessionManager) UpdateServiceAnnotation(ctx context.Context, sessionID, key, value string) error {
	session := m.GetSession(sessionID)
	if session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	ks, ok := session.(*KubernetesSession)
	if !ok {
		return fmt.Errorf("session is not a KubernetesSession")
	}

	serviceName := ks.ServiceName()

	// Get the current Service
	svc, err := m.client.CoreV1().Services(m.namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get service: %w", err)
	}

	// Update the annotation
	if svc.Annotations == nil {
		svc.Annotations = make(map[string]string)
	}
	svc.Annotations[key] = value

	// Update the Service
	_, err = m.client.CoreV1().Services(m.namespace).Update(ctx, svc, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update service annotation: %w", err)
	}

	return nil
}

// GetInitialMessage retrieves the initial message from Secret for a given session
func (m *KubernetesSessionManager) GetInitialMessage(ctx context.Context, session *KubernetesSession) string {
	return m.getInitialMessageFromSecret(ctx, session.ServiceName())
}

func (m *KubernetesSessionManager) ensurePersonalAPIKey(ctx context.Context, userID string) *entities.PersonalAPIKey {
	if m.personalAPIKeyRepo == nil || userID == "" {
		return nil
	}
	apiKey, err := m.personalAPIKeyRepo.FindByUserID(ctx, entities.UserID(userID))
	if err == nil && apiKey != nil {
		return apiKey
	}

	apiKey, err = personalapikey.NewGetOrCreatePersonalAPIKeyUseCase(m.personalAPIKeyRepo).Execute(ctx, entities.UserID(userID))
	if err != nil {
		log.Printf("[K8S_SESSION] Failed to ensure personal API key for user %s: %v", userID, err)
		return nil
	}
	if m.personalAPIKeyLoader != nil {
		// Register new keys immediately so in-session callbacks can authenticate
		// without waiting for a proxy restart and Kubernetes bootstrap.
		if loadErr := m.personalAPIKeyLoader.LoadPersonalAPIKey(ctx, apiKey); loadErr != nil {
			log.Printf("[K8S_SESSION] Warning: failed to register personal API key for user %s: %v", userID, loadErr)
		}
	}
	return apiKey
}

// buildSessionSettings constructs SessionSettings from RunServerRequest and session state.
// This consolidates buildEnvVars and envFrom logic into a single unified structure.
func (m *KubernetesSessionManager) buildSessionSettings(
	ctx context.Context,
	session *KubernetesSession,
	req *entities.RunServerRequest,
	webhookPayload []byte,
) *sessionsettings.SessionSettings {
	settings := &sessionsettings.SessionSettings{}

	// Session metadata
	scope := string(req.Scope)
	if scope == "" {
		scope = "user"
	}
	settings.Session = sessionsettings.SessionMeta{
		ID:                 session.id,
		UserID:             req.UserID,
		Scope:              scope,
		TeamID:             req.TeamID,
		AgentType:          req.AgentType,
		Teams:              req.Teams,
		ResumeFrom:         req.ResumeFrom,
		PersistenceEnabled: m.config.SessionPersistence.Backend != "",
	}
	if after, enabled, err := m.resolveAutoSuspendPolicy(ctx, session); err == nil {
		settings.Session.AutoSuspendEnabled = &enabled
		settings.Session.AutoSuspendMinutes = int(after / time.Minute)
	}
	settings.UnsyncedFilePaths = append([]string(nil), req.UnsyncedFilePaths...)
	for _, storage := range req.Storages {
		resolved := sessionsettings.StorageAttachment{
			StorageID: storage.StorageID, StoragePath: storage.StoragePath, MountPath: storage.MountPath, ReadOnly: storage.ReadOnly, Managed: storage.Managed,
			Kind: string(storage.Kind), Revision: storage.Revision,
		}
		for _, file := range storage.Files {
			if file.Deleted {
				continue
			}
			resolved.Files = append(resolved.Files, sessionsettings.StorageFile{
				Path: file.Path, Digest: file.Digest, Size: file.Size, Mode: file.Mode, Revision: file.Revision,
			})
		}
		settings.Storages = append(settings.Storages, resolved)
	}

	// Build env vars (mirrors buildEnvVars logic from line 2695)
	env := map[string]string{
		proxybinary.EnvName:   m.sessionBinaryPath(),
		"AGENTAPI_PORT":       fmt.Sprintf("%d", m.k8sConfig.BasePort),
		"AGENTAPI_SESSION_ID": session.id,
		"AGENTAPI_USER_ID":    req.UserID,
		"HOME":                "/home/agentapi",
		"GITHUB_APP_PEM_PATH": "/tmp/github-app/app.pem",
	}
	// The parent API resolves Helm-provided GitHub configuration into the
	// SessionSettings sent to dedicated/external session managers. Those
	// managers must not need access to the parent's Kubernetes Secrets.
	githubEnvVars := []string{"GITHUB_API", "GITHUB_URL"}
	if req.GithubToken == "" {
		githubEnvVars = append(githubEnvVars, "GITHUB_APP_ID", "GITHUB_INSTALLATION_ID", "GITHUB_APP_PEM", "REPOSITORY_RESTRICTION")
	}
	for _, envName := range githubEnvVars {
		if value := os.Getenv(envName); value != "" {
			env[envName] = value
		}
	}
	if req.ResumeFrom != "" {
		env["AGENTAPI_RESUME_FROM"] = req.ResumeFrom
	}

	// Add Claude Code telemetry configuration
	if m.k8sConfig.OtelCollectorEnabled {
		env["CLAUDE_CODE_ENABLE_TELEMETRY"] = "1"
		env["OTEL_METRICS_EXPORTER"] = "prometheus"
	}

	// Add Team ID if in team scope
	if req.Scope == entities.ScopeTeam && req.TeamID != "" {
		env["AGENTAPI_TEAM_ID"] = req.TeamID
	}

	// Add Agent Type if specified
	if req.AgentType != "" {
		env["AGENTAPI_AGENT_TYPE"] = req.AgentType
	}

	// Add CLAUDE_ARGS from request environment or proxy's environment
	claudeArgs := ""
	if req.Environment != nil {
		if v, ok := req.Environment["CLAUDE_ARGS"]; ok {
			claudeArgs = v
		}
	}
	if claudeArgs == "" {
		claudeArgs = os.Getenv("CLAUDE_ARGS")
	}
	if claudeArgs != "" {
		env["CLAUDE_ARGS"] = claudeArgs
	}

	// Add repository info if available
	if req.RepoInfo != nil {
		env["AGENTAPI_REPO_FULLNAME"] = req.RepoInfo.FullName
		env["AGENTAPI_CLONE_DIR"] = "/home/agentapi/workdir/repo"
	}

	// Add environment variables from request (except CLAUDE_ARGS which is already handled)
	for k, v := range req.Environment {
		if k != "CLAUDE_ARGS" {
			env[k] = v
		}
	}

	// Add VAPID environment variables for push notifications
	vapidEnvVars := []string{"VAPID_PUBLIC_KEY", "VAPID_PRIVATE_KEY", "VAPID_CONTACT_EMAIL"}
	for _, envName := range vapidEnvVars {
		if value := os.Getenv(envName); value != "" {
			env[envName] = value
		}
	}

	// Build list of secret names to expand into env map
	// Pod does not have permission to read secrets, so we need to expand them here
	var secretNames []string

	if req.GithubToken != "" {
		// When params.github_token is provided: embed token directly, no shared authentication secret needed
		env["GITHUB_TOKEN"] = req.GithubToken
	} else if m.k8sConfig.GitHubSecretName != "" {
		secretNames = append(secretNames, m.k8sConfig.GitHubSecretName)
	}
	if m.k8sConfig.GitHubConfigSecretName != "" {
		secretNames = append(secretNames, m.k8sConfig.GitHubConfigSecretName)
	}

	// Expand secrets into env map (GitHub secrets only)
	for _, secretName := range secretNames {
		secret, err := m.client.CoreV1().Secrets(m.namespace).Get(
			ctx,
			secretName,
			metav1.GetOptions{},
		)
		if err != nil {
			if !errors.IsNotFound(err) {
				log.Printf("[K8S_SESSION] Warning: failed to read secret %s for session settings: %v", secretName, err)
			}
			// Skip secrets that don't exist (they are all optional)
			continue
		}

		// Merge secret data into env map (later secrets override earlier ones due to iteration order)
		for k, v := range secret.Data {
			env[k] = string(v)
		}
	}

	// Expand personal API key directly from repository for user-scoped sessions
	// Treat empty scope as user scope (default behavior)
	if (req.Scope == entities.ScopeUser || req.Scope == "") && m.personalAPIKeyRepo != nil {
		apiKey := m.ensurePersonalAPIKey(ctx, req.UserID)
		if apiKey != nil {
			env["AGENTAPI_KEY"] = apiKey.APIKey()
			log.Printf("[K8S_SESSION] Added personal API key to session settings env for user %s", req.UserID)
		}
	}

	// Expand team env vars directly from repository for team-scoped sessions
	if req.Scope == entities.ScopeTeam && req.TeamID != "" && m.teamConfigRepo != nil {
		teamConfig, err := m.teamConfigRepo.FindByTeamID(ctx, req.TeamID)
		if err != nil {
			log.Printf("[K8S_SESSION] Team config not found for team %s in session settings: %v", req.TeamID, err)
		} else {
			if sa := teamConfig.ServiceAccount(); sa != nil {
				env["AGENTAPI_KEY"] = sa.APIKey()
				log.Printf("[K8S_SESSION] Added service account API key to session settings env for team %s", req.TeamID)
			}
			for k, v := range teamConfig.EnvVars() {
				env[k] = v
			}
		}
	}

	// Resolve and materialize settings from agentapi-settings-* Secrets.
	// This merges env_vars, bedrock credentials, oauth token, MCP servers,
	// marketplaces, plugins, and hooks from base → team → user → oneshot layers.
	materialized := m.resolveSettings(ctx, session, req)
	for k, v := range materialized.EnvVars {
		env[k] = v
	}
	m.setTeamGitHubInstallationToken(ctx, req, env)

	// Session profile settings override all team/user settings, including
	// Bedrock-derived environment variables and team credentials.
	for k, v := range req.ProfileEnvironment {
		env[k] = v
	}
	// Explicit session request values remain the highest-priority user input.
	for k, v := range req.Environment {
		env[k] = v
	}
	brokerConfigured := env["AGENTAPI_GITHUB_BROKER_URL"] != "" && env["AGENTAPI_GITHUB_BROKER_TOKEN"] != ""
	if brokerConfigured {
		stripDirectGitHubCredentials(env)
		log.Printf("[GITHUB_BROKER] Removed direct GitHub credentials from provision settings for session %s", session.id)
	}

	if req.AgentType == "pi" {
		ensurePiSettingsEnv(env)
	}

	m.injectSciaProxyEnv(env, req)

	// codex-acp explicitly sends its selected sandbox policy with every turn,
	// overriding sandbox_mode from ~/.codex/config.toml. Session Pods are already
	// isolated by agentapi-proxy, so start the adapter in its full-access mode to
	// avoid attempting to create a nested bubblewrap sandbox.
	if req.AgentType == "codex-acp" {
		env["INITIAL_AGENT_MODE"] = "agent-full-access"
	}

	if m.k8sConfig.CLIImage != "" {
		env[proxybinary.EnvName] = sessionCLIPath
	}
	settings.Env = env
	settings.Repositories = append([]sessionsettings.RepositoryConfig(nil), req.ProfileRepositories...)
	settings.UsageReportingEnabled = m.config.Usage.Enabled

	settings.CompatibleAPISecretMounted = len(req.CompatibleAPISecretProviders) > 0
	if !req.CompatibleAPISecretProviders["pi"] {
		settings.Pi = buildPiConfig(req.PiConnection)
	} else if req.AgentType == "pi" {
		connection := req.PiConnection.Clone()
		settings.Env["OPENAI_API_KEY"] = connection.APIKey
		connection.APIKey = "$OPENAI_API_KEY"
		settings.Pi = buildPiConfig(connection)
		connection.APIKey = ""
		settings.Pi.Connection = connection
	}

	// Claude config
	settingsJSON := materialized.SettingsJSON

	// Always inject a cycle Stop hook so that writing /tmp/check/CYCLE_ENABLED at
	// any point activates cycling without requiring a session restart.
	// The hook is a no-op when CYCLE_ENABLED does not exist (the cycle command exits
	// immediately with "CYCLE_ENABLED not found"), so it is safe to register
	// unconditionally.
	// The hook runs the cycle command in background (nohup ... &) so that it exits
	// immediately without blocking Claude Code's hook runner.
	{
		// The cycle message is stored in /tmp/check/CYCLE_ENABLED (written by the
		// provisioner via settings.Files below when CycleMessage is set).
		// The cycle command reads the message directly from that file.
		innerCmd := proxybinary.ShellReference() + " client cycle"
		if req.CycleMaxCount > 0 {
			innerCmd += fmt.Sprintf(" --max-count %d", req.CycleMaxCount)
		}
		// Wrap with nohup + background so the hook exits immediately (exit 0)
		// and the actual wait+send happens asynchronously after all hooks complete.
		command := fmt.Sprintf("nohup %s >> /tmp/cycle.log 2>&1 &", innerCmd)

		cycleHookEntry := map[string]interface{}{
			"hooks": []map[string]interface{}{
				{"type": "command", "command": command},
			},
		}

		if settingsJSON == nil {
			settingsJSON = make(map[string]interface{})
		}

		hooksMap, ok := settingsJSON["hooks"].(map[string]interface{})
		if !ok {
			hooksMap = make(map[string]interface{})
		}

		// Merge with existing Stop hooks (e.g., from oneshot settings)
		if existing, ok := hooksMap["Stop"].([]interface{}); ok {
			hooksMap["Stop"] = append(existing, cycleHookEntry)
		} else {
			hooksMap["Stop"] = []interface{}{cycleHookEntry}
		}

		settingsJSON["hooks"] = hooksMap
		log.Printf("[K8S_SESSION] Injected cycle Stop hook for session %s (max-count=%d)", session.id, req.CycleMaxCount)
	}

	settings.Claude = sessionsettings.ClaudeConfig{
		ClaudeJSON: map[string]interface{}{
			"hasCompletedOnboarding":        true,
			"bypassPermissionsModeAccepted": true,
		},
		SettingsJSON: settingsJSON,
		MCPServers:   materialized.MCPServers,
	}

	// For Codex ACP sessions, populate Codex-specific config.
	switch req.AgentType {
	case "codex-acp":
		settings.Codex = sessionsettings.CodexConfig{
			HooksJSON: buildCodexHooksJSON(settingsJSON),
			// Bypass permission prompts and disable Codex's own sandbox.
			// agentapi-proxy provides its own sandbox, so Codex's bubblewrap-based
			// sandbox is redundant and causes spurious permission requests.
			ConfigTOML: "approval-mode = \"full-auto\"\nsandbox_mode = \"danger-full-access\"\ncheck_for_update_on_startup = false\n",
			MCPServers: materialized.MCPServers,
		}
		log.Printf("[K8S_SESSION] Injected Codex hooks and set INITIAL_AGENT_MODE=agent-full-access, approval-mode=full-auto, sandbox_mode=danger-full-access, check_for_update_on_startup=false for session %s", session.id)
	}

	// Repository info
	if req.RepoInfo != nil && req.RepoInfo.FullName != "" {
		settings.Repository = &sessionsettings.RepositoryConfig{
			FullName: req.RepoInfo.FullName,
			CloneDir: "/home/agentapi/workdir/repo",
			Branch:   req.RepoInfo.Branch,
			PR:       req.RepoInfo.PR,
		}
	}

	// Initial message
	settings.InitialMessage = req.InitialMessage

	// Webhook payload
	if len(webhookPayload) > 0 {
		settings.WebhookPayload = string(webhookPayload)
	}

	// GitHub config
	if brokerConfigured {
		if m.k8sConfig.GitHubConfigSecretName != "" {
			settings.Github = &sessionsettings.GithubConfig{ConfigSecretName: m.k8sConfig.GitHubConfigSecretName}
		}
	} else if req.GithubToken != "" {
		settings.Github = &sessionsettings.GithubConfig{
			Token:            req.GithubToken,
			ConfigSecretName: m.k8sConfig.GitHubConfigSecretName,
		}
	} else if m.k8sConfig.GitHubSecretName != "" || m.k8sConfig.GitHubConfigSecretName != "" {
		settings.Github = &sessionsettings.GithubConfig{
			SecretName:       m.k8sConfig.GitHubSecretName,
			ConfigSecretName: m.k8sConfig.GitHubConfigSecretName,
		}
	}

	// Startup command (simplified version for now - full command logic in pod)
	switch req.AgentType {
	case "claude-acp":
		// acp-server bridges claude-agent-acp (ACP over stdio) to the agentapi HTTP interface.
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{proxybinary.FromMap(env)},
			Args: []string{
				"acp-server",
				"--port", fmt.Sprintf("%d", m.k8sConfig.BasePort),
				"--",
				"claude-agent-acp",
			},
		}
		// Bypass permission prompts for claude-acp sessions so tool calls
		// proceed without waiting for user approval.
		if settingsJSON == nil {
			settingsJSON = make(map[string]interface{})
		}
		settingsJSON["permissions"] = map[string]interface{}{
			"defaultMode": "bypassPermissions",
		}
	case "codex-acp":
		// acp-server bridges codex-acp (ACP adapter for OpenAI Codex) to the agentapi HTTP interface.
		// https://github.com/agentclientprotocol/codex-acp
		// --auto-approve bypasses the UI permission modal at the ACP bridge layer.
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{proxybinary.FromMap(env)},
			Args: []string{
				"acp-server",
				"--port", fmt.Sprintf("%d", m.k8sConfig.BasePort),
				"--auto-approve",
				"--",
				"codex-acp",
			},
		}
	case "pi":
		// acp-server bridges pi-acp to Pi. Providers are generated from the
		// selected compatible API connection.
		// https://github.com/svkozak/pi-acp
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{proxybinary.FromMap(env)},
			Args: []string{
				"acp-server",
				"--port", fmt.Sprintf("%d", m.k8sConfig.BasePort),
				"--auto-approve",
				"--",
				"pi-acp",
			},
			PreScript: piInstallPreScript + `
if [ -n "${CCPLANT_PI_PACKAGES:-}" ]; then
  printf '%s\n' "$CCPLANT_PI_PACKAGES" | while IFS= read -r package; do
    [ -n "$package" ] && pi install "$package"
  done
fi`,
		}
	case "cursor":
		// acp-server bridges Cursor Agent CLI's native ACP server to the agentapi HTTP interface.
		// https://cursor.com/docs/cli/acp
		// --auto-approve bypasses the UI permission modal at the ACP bridge layer.
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{proxybinary.FromMap(env)},
			Args: []string{
				"acp-server",
				"--port", fmt.Sprintf("%d", m.k8sConfig.BasePort),
				"--auto-approve",
				"--raw-json-log",
				"--",
				"agent", "acp",
			},
		}
	case "antigravity":
		// Antigravity CLI exposes its native ACP v1 server over stdio.
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{proxybinary.FromMap(env)},
			Args: []string{
				"acp-server",
				"--port", fmt.Sprintf("%d", m.k8sConfig.BasePort),
				"--auto-approve",
				"--",
				"agy", "acp",
			},
		}
	default:
		settings.Startup = sessionsettings.StartupConfig{
			Command: []string{"agentapi", "server"},
			Args:    []string{"--allowed-hosts", "*", "--allowed-origins", "*", "--port", fmt.Sprintf("%d", m.k8sConfig.BasePort)},
		}
	}
	settings.Startup.AutonomousLaunch = req.AutonomousLaunch
	settings.Startup.ACPCapabilities = req.ProfileACPCapabilities
	if len(settings.Startup.Args) > 0 && settings.Startup.Args[0] == "acp-server" {
		settings.Startup.Args = append(append([]string{"acp-server"}, settings.Startup.ACPCapabilityArgs()...), settings.Startup.Args[1:]...)
	}
	settings.Startup.CommandWrapperTemplate = req.ProfileCommandWrapper
	settings.PolicyYAML = req.ProfilePolicyYAML
	settings.AuthorizedTeamIDs = append([]string(nil), req.ProfileAuthorizedTeamIDs...)
	settings.AuthorizedTeamCapabilityToken = req.ProfileAPIRoleCapability
	if settings.AuthorizedTeamCapabilityToken == "" {
		settings.AuthorizedTeamCapabilityToken = deriveSessionTeamCapability(m.k8sConfig.ProvisionerToken, session.id, settings.AuthorizedTeamIDs)
	} else if m.k8sConfig.ProvisionerProxyURL != "" {
		// The provisioner uses this value for broker traffic. Its bootstrap URL
		// can point at an isolated manager that does not serve resource APIs.
		settings.Env[sessionsettings.ProxyEndpointEnv] = m.k8sConfig.ProvisionerProxyURL
	}

	// Slack integration: embed SlackParams so the provisioner can launch
	// acp-posts as a subprocess. This enables stock sessions (which have no
	// slack-integration sidecar) to forward agent output to Slack.
	// Use per-bot token secret if provided, fall back to server default.
	if req.SlackParams != nil && req.SlackParams.Channel != "" {
		slackSecretName := req.SlackParams.BotTokenSecretName
		if slackSecretName == "" {
			slackSecretName = m.k8sConfig.SlackBotTokenSecretName
		}
		if slackSecretName != "" {
			botTokenSecretKey := req.SlackParams.BotTokenSecretKey
			if botTokenSecretKey == "" {
				botTokenSecretKey = m.k8sConfig.SlackBotTokenSecretKey
			}
			if botTokenSecretKey == "" {
				botTokenSecretKey = defaultSlackBotTokenSecretKey
			}
			client, namespace := m.client, m.namespace
			if m.slackTokenClient != nil {
				client, namespace = m.slackTokenClient, m.slackTokenNamespace
			}
			secret, err := client.CoreV1().Secrets(namespace).Get(
				ctx,
				slackSecretName,
				metav1.GetOptions{},
			)
			if err != nil {
				log.Printf("[K8S_SESSION] Warning: failed to read Slack bot token secret %s for session %s: %v",
					slackSecretName, session.id, err)
			} else {
				botToken := string(secret.Data[botTokenSecretKey])
				if botToken != "" {
					settings.SlackParams = &sessionsettings.SlackParams{
						Channel:  req.SlackParams.Channel,
						ThreadTS: req.SlackParams.ThreadTS,
						BotToken: botToken,
					}
					log.Printf("[K8S_SESSION] SlackParams embedded in session settings for session %s (channel: %s, secret: %s)",
						session.id, req.SlackParams.Channel, slackSecretName)
				} else {
					log.Printf("[K8S_SESSION] Warning: Slack bot token secret %s key %s is empty for session %s",
						slackSecretName, botTokenSecretKey, session.id)
				}
			}
		}
	}

	// OtelCollector in-process config: otelcol always runs as a subprocess inside
	// the agentapi container, started by the provisioner after user context is known.
	// This ensures metrics labels are correct even with the stock inventory feature.
	if m.k8sConfig.OtelCollectorEnabled {
		scrapeInterval := "15s"
		if m.k8sConfig.OtelCollectorScrapeInterval != "" {
			scrapeInterval = m.k8sConfig.OtelCollectorScrapeInterval
		}
		claudeCodePort := 9464
		if m.k8sConfig.OtelCollectorClaudeCodePort > 0 {
			claudeCodePort = m.k8sConfig.OtelCollectorClaudeCodePort
		}
		exporterPort := 9090
		if m.k8sConfig.OtelCollectorExporterPort > 0 {
			exporterPort = m.k8sConfig.OtelCollectorExporterPort
		}

		scheduleID := "-"
		webhookID := "-"
		if req.Tags != nil {
			if v := req.Tags["schedule_id"]; v != "" {
				scheduleID = v
			}
			if v := req.Tags["webhook_id"]; v != "" {
				webhookID = v
			}
		}
		agentType := req.AgentType
		if agentType == "" {
			agentType = "-"
		}
		teamID := "-"
		if req.Scope == entities.ScopeTeam && req.TeamID != "" {
			teamID = req.TeamID
		}

		settings.OtelCollector = &sessionsettings.OtelCollectorConfig{
			Enabled:        true,
			ScrapeInterval: scrapeInterval,
			ClaudeCodePort: claudeCodePort,
			ExporterPort:   exporterPort,
			SessionID:      session.id,
			UserID:         req.UserID,
			TeamID:         teamID,
			ScheduleID:     scheduleID,
			WebhookID:      webhookID,
			AgentType:      agentType,
		}
		log.Printf("[K8S_SESSION] OtelCollector in-process config embedded for session %s", session.id)
	}

	// Embed managed files from the selected credential owner so that
	// stock pool pods (which have no user-specific volume mounts) can restore files
	// on startup via the provision endpoint payload.
	// Empty CredentialSource preserves the legacy behavior: user-scoped sessions
	// use the session creator and team-scoped sessions receive no credentials.
	credentialOwners := credentialOwnersForRequest(req)
	if req.CredentialSource != "" && req.CredentialSource != "session_user" && req.CredentialSource != "triggered_user" && req.CredentialSource != "github_sender" && req.CredentialSource != "team" && req.CredentialSource != "none" {
		log.Printf("[K8S_SESSION] Warning: unknown credential_source %q for session %s; credentials disabled", req.CredentialSource, session.id)
	}
	for _, credentialOwner := range credentialOwners {
		if credentialOwner == "" {
			continue
		}
		files, filesSecretName := m.loadCredentialFiles(ctx, credentialOwner)
		if len(files) == 0 {
			// Not found or no data is normal. Event-actor sources try the team owner next.
			continue
		}
		settings.Files = files
		settings.CredentialOwner = credentialOwner
		settings.CredentialSyncID = uuid.NewString()
		log.Printf("[K8S_SESSION] Embedded %d managed file(s) for credential owner %s (Secret %s) for session %s",
			len(settings.Files), credentialOwner, filesSecretName, session.id)
		break
	}

	// User-managed files retain their existing user-scope-only behavior; the
	// credential selector above controls authentication files only. The
	// repository is backed by the application KV store so the API and execution
	// plane always read the same source of truth.
	if grant, ok := auth.AuthorizeUserFileUse(ctx, session.id, req); ok && m.userFileRepo != nil {
		userFiles, userFilesErr := m.userFileRepo.ForSession(ctx, session.id, req.UserID, grant)
		if userFilesErr != nil {
			log.Printf("[K8S_SESSION] Warning: failed to load user files for %s: %v", req.UserID, userFilesErr)
		} else {
			userManagedFiles := make([]sessionsettings.ManagedFile, 0, len(userFiles))
			for _, file := range userFiles {
				if file == nil || file.Path() == "" {
					continue
				}
				userManagedFiles = append(userManagedFiles, sessionsettings.ManagedFile{
					Path:        file.Path(),
					Content:     file.Content(),
					Permissions: file.Permissions(),
				})
			}
			if len(userManagedFiles) > 0 {
				settings.Files = append(settings.Files, userManagedFiles...)
				log.Printf("[K8S_SESSION] Embedded %d user file(s) from application KV store for session %s",
					len(userManagedFiles), session.id)
			}
		}
	}
	// Profile files are profile-owned and are included even for team sessions.
	// They are embedded directly in the provision payload rather than stored in
	// the user files Secret.
	if len(req.ProfileFiles) > 0 {
		profileFiles := make([]sessionsettings.ManagedFile, len(req.ProfileFiles))
		copy(profileFiles, req.ProfileFiles)
		settings.Files = append(settings.Files, profileFiles...)
		log.Printf("[K8S_SESSION] Embedded %d session profile file(s) for session %s", len(profileFiles), session.id)
	}
	if promptFile := profileSystemPromptFile(req.AgentType, req.ProfileSystemPrompt); promptFile != nil {
		settings.Files = append(settings.Files, *promptFile)
		log.Printf("[K8S_SESSION] Injected session profile system prompt for agent type %s in session %s", req.AgentType, session.id)
	}

	// Materialize only the settings Secrets selected by the session profile.
	// The profile IDs and SettingsTeamID are server-resolved launch capabilities,
	// so this keeps both environment and file projections scoped to the same
	// immutable selection used by the session-local settings-secret API.
	grant := authorizeProfileProjection(session.id, req, settings)
	m.applyProfileSecretProjections(ctx, session.id, req, settings, grant)

	// When CycleMessage is set, write the message into /tmp/check/CYCLE_ENABLED so
	// the provisioner creates it on startup.  The cycle command reads the message
	// directly from this file, so no message argument is needed in the Stop hook.
	// Deleting CYCLE_ENABLED (done by the agent when the goal is met, or when
	// --max-count is reached) disables further cycles without any extra marker file.
	if req.CycleMessage != "" {
		settings.Files = append(settings.Files, sessionsettings.ManagedFile{
			Path:    "/tmp/check/CYCLE_ENABLED",
			Content: req.CycleMessage,
		})
		log.Printf("[K8S_SESSION] Injected CYCLE_ENABLED file (with message) for session %s", session.id)
	}

	// Embed sandbox configuration - always enabled. Apply the same defaults here
	// as direct allocation does because external allocations build and forward
	// these settings before the remote manager runs allocateSessionDirect.
	applySandboxDefaults(req)
	effectiveSandbox := m.resolveSandboxParams(ctx, req)
	settings.Sandbox = &sessionsettings.SandboxConfig{
		Enabled:        true,
		PolicyID:       req.Sandbox.PolicyID,
		PolicyVersion:  effectiveSandbox.PolicyVersion,
		AllowedDomains: effectiveSandbox.AllowedDomains,
		DeniedDomains:  effectiveSandbox.DeniedDomains,
		CountMode:      effectiveSandbox.CountMode,
	}
	log.Printf("[K8S_SESSION] Network sandbox enabled for session %s (policy: %s, allowed: %v, denied: %v, count_mode=%t)", session.id, req.Sandbox.PolicyID, effectiveSandbox.AllowedDomains, effectiveSandbox.DeniedDomains, effectiveSandbox.CountMode)

	// Embed Docker-in-Docker configuration when enabled.
	if req.Docker != nil && req.Docker.Enabled {
		registries := make([]sessionsettings.RegistryConfig, 0, len(req.Docker.Registries))
		for _, r := range req.Docker.Registries {
			registries = append(registries, sessionsettings.RegistryConfig{
				Server:     r.Server,
				Username:   r.Username,
				Password:   r.Password,
				SecretName: r.SecretName,
				Insecure:   r.Insecure,
			})
		}
		settings.Docker = &sessionsettings.DockerConfig{
			Enabled:    true,
			Registries: registries,
		}
		log.Printf("[K8S_SESSION] DinD enabled for session %s (registries: %d)", session.id, len(registries))
	}
	settings.ParentRuntime = req.ParentRuntime
	applyModelConnections(settings, req)
	applyBedrockCredentialsProfile(settings)

	return settings
}

// A launch request is internal. Its references were resolved from each
// profile in the inheritance chain, never from the runtime's query.
type profileProjectionGrant struct {
	request                     *entities.RunServerRequest
	destination                 *sessionsettings.SessionSettings
	session, owner, team, scope string
	generation                  int64
	refs                        []entities.ProfileSecretReference
}

func authorizeProfileProjection(sessionID string, req *entities.RunServerRequest, settings *sessionsettings.SessionSettings) profileProjectionGrant {
	refs := append([]entities.ProfileSecretReference(nil), req.ProfileSecretReferences...)
	if len(refs) == 0 {
		settingsName := settingsNameForRequest(req)
		for _, id := range req.ProfileSecretIDs {
			refs = append(refs, entities.ProfileSecretReference{SettingsName: settingsName, SecretID: id})
		}
	}
	g := profileProjectionGrant{request: req, destination: settings, session: sessionID, owner: req.UserID, team: req.TeamID, scope: string(req.Scope), refs: refs}
	if req.ParentRuntime != nil {
		g.generation = req.ParentRuntime.Generation
	}
	return g
}

func (g profileProjectionGrant) allows(id string, req *entities.RunServerRequest, settings *sessionsettings.SessionSettings) bool {
	if id == "" || g.session != id || g.request != req || req == nil || g.destination != settings || settings == nil || settings.Session.ID != id || req.UserID != g.owner || req.TeamID != g.team || string(req.Scope) != g.scope {
		return false
	}
	if req.ParentRuntime != nil {
		return req.ParentRuntime.SessionID == id && req.ParentRuntime.Generation == g.generation
	}
	return g.generation == 0
}

func (m *KubernetesSessionManager) applyProfileSecretProjections(
	ctx context.Context,
	sessionID string,
	req *entities.RunServerRequest,
	settings *sessionsettings.SessionSettings,
	grant profileProjectionGrant,
) {
	if m.settingsRepo == nil || !grant.allows(sessionID, req, settings) || len(grant.refs) == 0 {
		return
	}
	occupiedPaths := make(map[string]struct{}, len(settings.Files))
	for _, file := range settings.Files {
		occupiedPaths[file.Path] = struct{}{}
	}
	envCount, fileCount := 0, 0
	settingsCache := make(map[string]*entities.Settings)
	for _, ref := range grant.refs {
		if ref.SettingsName == "" || ref.SecretID == "" {
			continue
		}
		stored, loaded := settingsCache[ref.SettingsName]
		if !loaded {
			var err error
			stored, err = m.settingsRepo.FindByName(settingsaccess.Launch(ctx, ref.SettingsName), ref.SettingsName)
			if err != nil {
				log.Printf("[K8S_SESSION] Warning: failed to resolve profile Secret projections for session %s: %v", sessionID, err)
			}
			settingsCache[ref.SettingsName] = stored
		}
		if stored == nil || stored.Name() != ref.SettingsName || !grant.allows(sessionID, req, settings) {
			continue
		}
		for _, secret := range stored.SecretSettings() {
			if secret.ID != ref.SecretID {
				continue
			}
			for _, projection := range secret.Projections {
				value, ok := secret.Values[projection.Key]
				if !ok {
					continue
				}
				switch projection.Type {
				case "env":
					if projection.EnvName == "" {
						continue
					}
					if settings.Env == nil {
						settings.Env = make(map[string]string)
					}
					if _, exists := settings.Env[projection.EnvName]; exists {
						log.Printf("[K8S_SESSION] Warning: skipped profile Secret environment projection that conflicts with existing session environment for session %s", sessionID)
						continue
					}
					settings.Env[projection.EnvName] = value
					envCount++
				case "file":
					if projection.Path == "" {
						continue
					}
					if _, exists := occupiedPaths[projection.Path]; exists {
						log.Printf("[K8S_SESSION] Warning: skipped profile Secret file projection that conflicts with an existing session file for session %s", sessionID)
						continue
					}
					settings.Files = append(settings.Files, sessionsettings.ManagedFile{
						Path: projection.Path, Content: value, Permissions: projection.Permissions,
					})
					occupiedPaths[projection.Path] = struct{}{}
					settings.UnsyncedFilePaths = appendUniqueString(settings.UnsyncedFilePaths, projection.Path)
					fileCount++
				}
			}
		}
	}
	if envCount > 0 || fileCount > 0 {
		log.Printf("[K8S_SESSION] Materialized %d environment and %d file profile Secret projection(s) for session %s", envCount, fileCount, sessionID)
	}
}

func appendUniqueString(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func profileSystemPromptFile(agentType, content string) *sessionsettings.ManagedFile {
	if strings.TrimSpace(content) == "" {
		return nil
	}

	var path string
	switch agentType {
	case "claude-acp", "codex-acp":
		// Preserve existing profiles that exceed the AIR payload limit.
		if len(content) <= acp.MaxCustomInstructionsBytes {
			return &sessionsettings.ManagedFile{Path: acp.ProfileInstructionsPath, Content: content, Permissions: "0600"}
		}
		if agentType == "codex-acp" {
			path = "/home/agentapi/.codex/AGENTS.md"
		} else {
			path = "/home/agentapi/.claude/CLAUDE.md"
		}
	case "claude-legacy":
		path = "/home/agentapi/.claude/CLAUDE.md"
	case "pi":
		path = "/home/agentapi/.pi/agent/AGENTS.md"
	case "cursor", "antigravity":
		path = "/home/agentapi/workdir/repo/AGENTS.md"
	default:
		return nil
	}
	return &sessionsettings.ManagedFile{Path: path, Content: content, Permissions: "0644"}
}

func filterManagedStoragesForAgent(storages []entities.ResolvedStorageAttachment, agentType string) []entities.ResolvedStorageAttachment {
	agent := ""
	if strings.Contains(agentType, "codex") {
		agent = "codex"
	} else if strings.Contains(agentType, "claude") {
		agent = "claude"
	}
	result := make([]entities.ResolvedStorageAttachment, 0, len(storages))
	for _, storage := range storages {
		if storage.Managed && strings.HasPrefix(storage.StoragePath, "session-state/") && !strings.HasPrefix(storage.StoragePath, "session-state/acp/") {
			if (strings.Contains(storage.StoragePath, "/codex") && agent != "codex") || (strings.Contains(storage.StoragePath, "/claude") && agent != "claude") {
				continue
			}
		}
		if storage.Managed && strings.HasPrefix(storage.StoragePath, "session-state/acp/") && !strings.HasSuffix(storage.StoragePath, "/"+agent) {
			continue
		}
		result = append(result, storage)
	}
	return result
}

func (m *KubernetesSessionManager) setTeamGitHubInstallationToken(
	ctx context.Context,
	req *entities.RunServerRequest,
	env map[string]string,
) {
	if req.Scope != entities.ScopeTeam || req.TeamID == "" || m.settingsRepo == nil {
		return
	}

	teamSettings, err := m.settingsRepo.FindByName(settingsaccess.Launch(ctx, req.TeamID), req.TeamID)
	if err != nil {
		return
	}
	installationID := teamSettings.GitHubAppInstallationID()
	if installationID == "" {
		return
	}
	env["GITHUB_INSTALLATION_ID"] = installationID

	appID := env["GITHUB_APP_ID"]
	pem := env["GITHUB_APP_PEM"]
	if appID == "" || pem == "" {
		delete(env, "GITHUB_TOKEN")
		log.Printf("[K8S_SESSION] Warning: team %s has a GitHub App installation ID but App credentials are unavailable", req.TeamID)
		return
	}

	repoFullName := ""
	if req.RepoInfo != nil {
		repoFullName = req.RepoInfo.FullName
	}
	token, err := startup.GenerateGitHubAppTokenFromPEM(appID, installationID, []byte(pem), repoFullName)
	if err != nil {
		delete(env, "GITHUB_TOKEN")
		log.Printf("[K8S_SESSION] Warning: failed to generate GitHub App token for team %s: %v", req.TeamID, err)
		return
	}

	env["GITHUB_TOKEN"] = token
	log.Printf("[K8S_SESSION] Added GitHub App installation token to session settings for team %s", req.TeamID)
}

func stripDirectGitHubCredentials(env map[string]string) {
	for _, name := range []string{
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"GITHUB_PERSONAL_ACCESS_TOKEN", "GITHUB_APP_ID", "GITHUB_INSTALLATION_ID",
		"GITHUB_APP_PEM", "GITHUB_APP_PEM_PATH", "REPOSITORY_RESTRICTION",
	} {
		delete(env, name)
	}
}

func buildPiConfig(connection *modelprovider.Connection) sessionsettings.PiConfig {
	if connection == nil || !connection.Compatible() {
		return sessionsettings.PiConfig{}
	}
	contextWindow := int64(128000)
	if connection.ContextWindow != nil {
		contextWindow = *connection.ContextWindow
	}
	model := map[string]interface{}{
		"id":            connection.Model,
		"name":          connection.Model,
		"reasoning":     false,
		"input":         []interface{}{"text"},
		"contextWindow": contextWindow,
		"maxTokens":     16384,
	}
	if connection.MaxOutputTokens != nil {
		model["maxTokens"] = *connection.MaxOutputTokens
		model["compat"] = map[string]interface{}{"maxTokensField": "max_tokens"}
		model["samplingParams"] = map[string]interface{}{"max_tokens": *connection.MaxOutputTokens}
	}
	providerConfig := map[string]interface{}{
		"baseUrl": connection.BaseURL,
		"api":     "openai-completions",
		"models":  []interface{}{model},
	}
	if connection.Authentication == "api_key" {
		providerConfig["apiKey"] = connection.APIKey
	} else {
		// Pi requires a credential value even for endpoints without auth.
		providerConfig["apiKey"] = "none"
	}
	return sessionsettings.PiConfig{
		SettingsJSON: map[string]interface{}{
			"defaultProvider": "ccplant",
			"defaultModel":    connection.Model,
		},
		ModelsJSON: map[string]interface{}{
			"providers": map[string]interface{}{
				"ccplant": providerConfig,
			},
		},
	}
}

func (m *KubernetesSessionManager) injectSciaProxyEnv(env map[string]string, req *entities.RunServerRequest) {
	if m.config == nil || !m.config.Scia.Enabled {
		return
	}

	scia := m.config.Scia
	if !m.sciaSessionSidecarEnabled(req) {
		if scia.Credential != "" {
			env["AGENTAPI_SCIA_GOOGLE_CREDENTIAL"] = scia.Credential
		}
		if scia.TodoistCredential != "" {
			env["AGENTAPI_SCIA_TODOIST_CREDENTIAL"] = scia.TodoistCredential
		}
		if scia.UserNamespace != "" {
			env["AGENTAPI_SCIA_USER_NAMESPACE"] = scia.UserNamespace
		}
		if scia.PublicBaseURL != "" {
			env["AGENTAPI_SCIA_PUBLIC_BASE_URL"] = scia.PublicBaseURL
		}
		return
	}

	port := scia.SessionSidecarPort
	if port == 0 {
		port = 18081
	}
	userNamespace := scia.UserNamespace
	if userNamespace == "" {
		userNamespace = sanitizeSciaDynamicUserID(env["AGENTAPI_USER_ID"])
	}
	credential := scia.Credential
	if credential == "" && userNamespace != "" {
		credential = userNamespace + ".google"
	}
	proxyURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	env["AGENTAPI_SCIA_PROXY_URL"] = proxyURL
	env["HTTP_PROXY"] = proxyURL
	env["HTTPS_PROXY"] = proxyURL
	env["http_proxy"] = proxyURL
	env["https_proxy"] = proxyURL
	env["NO_PROXY"] = mergeNoProxy(mergeNoProxy(sciaNoProxyBase, env["NO_PROXY"]), scia.NoProxy)
	env["no_proxy"] = mergeNoProxy(mergeNoProxy(sciaNoProxyBase, env["no_proxy"]), scia.NoProxy)
	env["SSL_CERT_FILE"] = sciaCABundlePath
	env["REQUESTS_CA_BUNDLE"] = sciaCABundlePath
	env["CURL_CA_BUNDLE"] = sciaCABundlePath
	env["GIT_SSL_CAINFO"] = sciaCABundlePath
	env["NODE_EXTRA_CA_CERTS"] = sciaCAPath
	if credential != "" {
		env["AGENTAPI_SCIA_GOOGLE_CREDENTIAL"] = credential
	}
	todoistCredential := scia.TodoistCredential
	if todoistCredential == "" && userNamespace != "" {
		todoistCredential = userNamespace + ".todoist"
	}
	if todoistCredential != "" {
		env["AGENTAPI_SCIA_TODOIST_CREDENTIAL"] = todoistCredential
	}
	if userNamespace != "" {
		env["AGENTAPI_SCIA_USER_NAMESPACE"] = userNamespace
	}
	if scia.PublicBaseURL != "" {
		env["AGENTAPI_SCIA_PUBLIC_BASE_URL"] = scia.PublicBaseURL
	}
}

func mergeNoProxy(existing, extra string) string {
	seen := map[string]bool{}
	values := make([]string, 0)
	for _, list := range []string{existing, extra} {
		for _, part := range strings.Split(list, ",") {
			part = strings.TrimSpace(part)
			if part == "" || seen[part] {
				continue
			}
			seen[part] = true
			values = append(values, part)
		}
	}
	return strings.Join(values, ",")
}

// createSessionSettingsSecretFromSettings creates the unified session settings Secret
// from a pre-built SessionSettings struct.
// This Secret is used by agent-provisioner for auto-provisioning on Pod restart.
func (m *KubernetesSessionManager) createSessionSettingsSecretFromSettings(
	ctx context.Context,
	session *KubernetesSession,
	req *entities.RunServerRequest,
	settings *sessionsettings.SessionSettings,
) error {
	yamlData, err := marshalMountedSessionSettings(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal session settings to YAML: %w", err)
	}

	secretName := fmt.Sprintf("agentapi-session-%s-settings", session.id)

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       m.namespace,
			OwnerReferences: m.sessionServiceOwnerReferences(ctx, session.id),
			Labels: map[string]string{
				"agentapi.proxy/session-id": session.id,
				"agentapi.proxy/user-id":    sanitizeLabelValue(req.UserID),
				"agentapi.proxy/resource":   "session-settings",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"settings.yaml": yamlData,
		},
	}

	_, err = m.client.CoreV1().Secrets(m.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create session settings secret: %w", err)
	}

	log.Printf("[K8S_SESSION] Created session settings Secret %s for session %s", secretName, session.id)
	return nil
}

// marshalMountedSessionSettings removes bootstrap-only credentials from the
// settings file visible to the agent. The provisioner receives the complete
// settings through the authenticated claim response and keeps the key only in
// memory for its local CLI broker.
func marshalMountedSessionSettings(settings *sessionsettings.SessionSettings) ([]byte, error) {
	persisted := *settings
	persisted.Env = maps.Clone(settings.Env)
	delete(persisted.Env, "AGENTAPI_KEY")
	return sessionsettings.MarshalYAML(&persisted)
}

// deleteSessionSettingsSecret deletes the unified session settings Secret.
func (m *KubernetesSessionManager) deleteSessionSettingsSecret(ctx context.Context, session *KubernetesSession) error {
	secretName := fmt.Sprintf("agentapi-session-%s-settings", session.id)
	err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	if err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("failed to delete session settings secret: %w", err)
	}
	return nil
}

// deleteOneshotSettingsSecret deletes the oneshot settings Secret.
// This fixes the existing bug where oneshot-settings secrets were not being cleaned up.
func (m *KubernetesSessionManager) deleteOneshotSettingsSecret(ctx context.Context, session *KubernetesSession) error {
	secretName := fmt.Sprintf("%s-oneshot-settings", session.ServiceName())
	err := m.client.CoreV1().Secrets(m.namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	if err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("failed to delete oneshot settings secret: %w", err)
	}
	return nil
}

// readSettingsPatch reads the settings.json from an agentapi-settings-* Secret
// and returns it as a SettingsPatch. Returns nil if the secret does not exist or cannot be parsed.
func (m *KubernetesSessionManager) readSettingsPatch(ctx context.Context, secretName, owner string) *settingspatch.SettingsPatch {
	client, namespace := m.client, m.namespace
	if m.settingsSecretClient != nil {
		client, namespace = m.settingsSecretClient, m.settingsSecretNamespace
	}
	if !settingsaccess.Allows(ctx, owner) {
		return nil
	}
	if owner == "base" {
		ctx = authzscope.WithBaseSettingsRead(ctx, namespace, secretName)
	}
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if !errors.IsNotFound(err) {
			log.Printf("[K8S_SESSION] Warning: failed to read settings secret %s: %v", secretName, err)
		}
		return nil
	}
	data, ok := secret.Data["settings.json"]
	if !ok {
		return nil
	}
	var doc struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	label := secret.Labels["agentapi.proxy/settings-name"]
	// Unmanaged launch patches predate JSON ownership. A selected org/slug
	// was stored as org-slug. Never use this compatibility path for managed
	// Settings or to override explicit ownership.
	if doc.Name == "" && label == "" && secret.Labels["agentapi.proxy/settings"] != "true" {
		legacyKey := strings.Replace(owner, "/", "-", 1)
		if owner == "base" || (legacyKey == sanitizeSecretName(owner) && secret.Name == "agentapi-settings-"+legacyKey) {
			doc.Name = owner
		}
	}
	if settingsaccess.StoredName(doc.Name, label, secret.Annotations) != owner || label != "" && label != sanitizeLabelValue(owner) {
		return nil
	}
	patch, err := settingspatch.FromJSON(data)
	if err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to parse settings.json from secret %s: %v", secretName, err)
		return nil
	}
	return &patch
}

// readLegacyBaseMCPPatch reads the organization-wide MCP configuration used
// before MCP servers were folded into agentapi-settings-base. The persistence
// client may be backed by Kubernetes or by the libSQL compatibility adapter.
func (m *KubernetesSessionManager) readLegacyBaseMCPPatch(ctx context.Context, secretName string) *settingspatch.SettingsPatch {
	if secretName == "" {
		return nil
	}
	client, namespace := m.client, m.namespace
	if m.settingsSecretClient != nil {
		client, namespace = m.settingsSecretClient, m.settingsSecretNamespace
	}
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if !errors.IsNotFound(err) {
			log.Printf("[K8S_SESSION] Warning: failed to read legacy MCP base secret %s: %v", secretName, err)
		}
		return nil
	}
	data, ok := secret.Data["mcp-servers.json"]
	if !ok {
		return nil
	}
	var legacy struct {
		MCPServers map[string]*settingspatch.MCPServerPatch `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to parse mcp-servers.json from secret %s: %v", secretName, err)
		return nil
	}
	if len(legacy.MCPServers) == 0 {
		return nil
	}
	return &settingspatch.SettingsPatch{MCPServers: legacy.MCPServers}
}

// readSettingsPatchByName reads an agentapi settings entry through SettingsRepository.
// The repository is responsible for storage details such as the settings-managed environment Secret, so
// session startup receives plaintext values before merge/materialize.
func (m *KubernetesSessionManager) readSettingsPatchByName(ctx context.Context, settingsName string) *settingspatch.SettingsPatch {
	if settingsName != "base" {
		ctx = settingsaccess.Launch(ctx, settingsName)
	}
	if !settingsaccess.Allows(ctx, settingsName) {
		return nil
	}
	secretName := fmt.Sprintf("agentapi-settings-%s", sanitizeSecretName(settingsName))
	rawPatch := m.readSettingsPatch(ctx, secretName, settingsName)
	if m.settingsRepo == nil {
		return rawPatch
	}
	settings, err := m.settingsRepo.FindByName(ctx, settingsName)
	if err != nil {
		return rawPatch
	}
	if rawPatch != nil {
		patch := *rawPatch
		if len(settings.SecretBindings) > 0 {
			resolved := settingsToPatch(settings)
			patch.OAuthToken = resolved.OAuthToken
			patch.Bedrock = resolved.Bedrock
			patch.MCPServers = resolved.MCPServers
		}
		if envVars := settings.EnvVars(); len(envVars) > 0 {
			patch.EnvVars = cloneStringMap(envVars)
		}
		return &patch
	}
	patch := settingsToPatch(settings)
	return &patch
}

func settingsToPatch(settings *entities.Settings) settingspatch.SettingsPatch {
	patch := settingspatch.SettingsPatch{
		AuthMode:        string(settings.AuthMode()),
		OAuthToken:      settings.ClaudeCodeOAuthToken(),
		EnvVars:         cloneStringMap(settings.EnvVars()),
		EnabledPlugins:  append([]string(nil), settings.EnabledPlugins()...),
		Skills:          append([]string(nil), settings.Skills()...),
		PreferredTeamID: settings.PreferredTeamID(),
	}

	if bedrock := settings.Bedrock(); bedrock != nil {
		patch.Bedrock = &settingspatch.BedrockPatch{
			Model:           bedrock.Model(),
			AccessKeyID:     bedrock.AccessKeyID(),
			SecretAccessKey: bedrock.SecretAccessKey(),
			RoleARN:         bedrock.RoleARN(),
			Profile:         bedrock.Profile(),
		}
	}

	if mcpServers := settings.MCPServers(); mcpServers != nil && !mcpServers.IsEmpty() {
		patch.MCPServers = make(map[string]*settingspatch.MCPServerPatch, len(mcpServers.Servers()))
		for name, server := range mcpServers.Servers() {
			patch.MCPServers[name] = &settingspatch.MCPServerPatch{
				Type:    server.Type(),
				URL:     server.URL(),
				Command: server.Command(),
				Args:    append([]string(nil), server.Args()...),
				Env:     cloneStringMap(server.Env()),
				Headers: cloneStringMap(server.Headers()),
			}
		}
	}

	if marketplaces := settings.Marketplaces(); marketplaces != nil && !marketplaces.IsEmpty() {
		patch.Marketplaces = make(map[string]*settingspatch.MarketplacePatch, len(marketplaces.Marketplaces()))
		for name, marketplace := range marketplaces.Marketplaces() {
			patch.Marketplaces[name] = &settingspatch.MarketplacePatch{URL: marketplace.URL()}
		}
	}

	return patch
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// resolveSettings reads settings patches from the relevant Kubernetes Secrets
// (base → team[] → user → oneshot) and returns materialized session configuration.
//
// This is the single entry point for all settings merging. It replaces the previous
// dual-path approach (readAgentapiSettingsSecret + expandSettingsToEnv for env vars,
// and mergeSettingsAndMCP for Claude settings JSON).
//
// When the user has preferred_team_id set in their personal settings, only that team's
// settings are applied (instead of all teams). This allows users to explicitly choose
// which team's settings (Bedrock, MCP servers, env vars, etc.) to use.
func (m *KubernetesSessionManager) resolveSettings(
	ctx context.Context,
	session *KubernetesSession,
	req *entities.RunServerRequest,
) settingspatch.MaterializedSettings {
	m.refreshConfig()
	var layers []settingspatch.SettingsPatch
	if m.configProvider != nil {
		layers = append(layers, m.configProvider.AgentDefaults())
	}

	appendSettingsIfExists := func(settingsName string) {
		if p := m.readSettingsPatchByName(ctx, settingsName); p != nil {
			layers = append(layers, *p)
		}
	}

	// 1. legacy MCP base, then unified base. The unified base wins on conflicts.
	if p := m.readLegacyBaseMCPPatch(ctx, m.k8sConfig.MCPServersBaseSecret); p != nil {
		layers = append(layers, *p)
	}
	if m.k8sConfig.SettingsBaseSecret != "" {
		var base *settingspatch.SettingsPatch
		if m.k8sConfig.SettingsBaseSecret == "agentapi-settings-base" {
			base = m.readSettingsPatchByName(settingsaccess.Base(ctx), "base")
		} else {
			base = m.readSettingsPatch(settingsaccess.Base(ctx), m.k8sConfig.SettingsBaseSecret, "base")
		}
		if base != nil {
			layers = append(layers, *base)
		} else {
			log.Printf("[K8S_SESSION] Warning: base settings secret %s could not be read", m.k8sConfig.SettingsBaseSecret)
		}
	}

	// 2. teams (in order)
	if req.SettingsTeamID != "" {
		appendSettingsIfExists(req.SettingsTeamID)
		// A team profile used in personal scope keeps the team's profile and
		// Secret capability scope, while personal authentication and user-level
		// settings remain owned by the session user.
		if req.CredentialSource == "session_user" && req.UserID != "" {
			appendSettingsIfExists(req.UserID)
		}
	} else if req.Scope == entities.ScopeTeam && req.TeamID != "" {
		// Team-scoped session: always use the specified team only (preferred_team_id is ignored)
		appendSettingsIfExists(req.TeamID)
		if req.CredentialSource == "github_sender" && req.TriggeredUserID != "" {
			if senderSettings := m.readSettingsPatchByName(ctx, req.TriggeredUserID); senderSettings != nil {
				layers = append(layers, settingspatch.SettingsPatch{
					AuthMode:   senderSettings.AuthMode,
					OAuthToken: senderSettings.OAuthToken,
					EnvVars:    cloneStringMap(senderSettings.EnvVars),
				})
			}
		}
	} else {
		// User-scoped session: check if the user has a preferred team set
		preferredTeamID := m.resolvePreferredTeamID(ctx, req)
		if preferredTeamID != "" {
			// Use only the preferred team's settings
			log.Printf("[K8S_SESSION] Using preferred team settings: %s", preferredTeamID)
			appendSettingsIfExists(preferredTeamID)
		} else {
			// Default: apply all teams in order
			for _, team := range req.Teams {
				appendSettingsIfExists(team)
			}
		}
		// 3. user
		if req.UserID != "" {
			appendSettingsIfExists(req.UserID)
		}
	}

	// 4. session profile
	if req.ProfileMCPServers != nil && !req.ProfileMCPServers.IsEmpty() {
		layers = append(layers, settingsToMCPProfilePatch(req.ProfileMCPServers))
	}
	if len(req.ProfileSkills) > 0 {
		layers = append(layers, settingspatch.SettingsPatch{Skills: append([]string(nil), req.ProfileSkills...)})
	}

	resolved := settingspatch.Resolve(layers...)
	// Materialize credentials for the selected session method, including when
	// a legacy oneshot patch contains a different default authentication mode.
	if req.ClaudeAuthMode != "" {
		resolved.AuthMode = req.ClaudeAuthMode
	}
	materialized, err := settingspatch.Materialize(resolved)
	if err != nil {
		log.Printf("[K8S_SESSION] Warning: failed to materialize settings: %v", err)
	}
	return materialized
}

func settingsToMCPProfilePatch(servers *entities.MCPServersSettings) settingspatch.SettingsPatch {
	patch := settingspatch.SettingsPatch{MCPServers: make(map[string]*settingspatch.MCPServerPatch)}
	for name, server := range servers.Servers() {
		patch.MCPServers[name] = &settingspatch.MCPServerPatch{
			Type: server.Type(), URL: server.URL(), Command: server.Command(),
			Args: append([]string(nil), server.Args()...), Env: cloneMCPStringMap(server.Env()),
			Headers: cloneMCPStringMap(server.Headers()),
		}
	}
	return patch
}

func cloneMCPStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

// resolvePreferredTeamID reads the user's personal settings to determine if a preferred team
// is configured. Returns the preferred team ID if it is set and the user belongs to that team,
// otherwise returns "".
func (m *KubernetesSessionManager) resolvePreferredTeamID(ctx context.Context, req *entities.RunServerRequest) string {
	if req.UserID == "" {
		return ""
	}
	userPatch := m.readSettingsPatchByName(ctx, req.UserID)
	if userPatch == nil {
		userSecretName := fmt.Sprintf("agentapi-settings-%s", sanitizeSecretName(req.UserID))
		userPatch = m.readSettingsPatch(settingsaccess.Launch(ctx, req.UserID), userSecretName, req.UserID)
	}
	if userPatch == nil || userPatch.PreferredTeamID == "" {
		return ""
	}
	// Security check: ensure the preferred team is one the user actually belongs to
	for _, team := range req.Teams {
		if team == userPatch.PreferredTeamID {
			return userPatch.PreferredTeamID
		}
	}
	log.Printf("[K8S_SESSION] Warning: preferred_team_id %q is not in user's team list, falling back to all teams", userPatch.PreferredTeamID)
	return ""
}

// BuildRemoteProvisionSettings implements portrepos.RemoteProvisionSettingsBuilder.
// It builds a fully-resolved SessionSettings for forwarding to an external session manager (External Session Manager).
// All settings layers (base → team → user) are resolved so that External Session Manager can create the session
// without needing to re-resolve secrets from its own cluster.
func (m *KubernetesSessionManager) BuildRemoteProvisionSettings(
	ctx context.Context,
	sessionID string,
	req *entities.RunServerRequest,
) (*sessionsettings.SessionSettings, error) {
	if err := m.prepareModelConnections(ctx, req); err != nil {
		return nil, err
	}
	req.AgentType = m.resolveAutoAgentType(ctx, req)
	req.AgentType = supportedAgentTypeOrDefault(req.AgentType)
	applySelectedAgentDefaultModel(req)
	if err := validateMountedCompatibleAPIModel(req); err != nil {
		return nil, err
	}
	// Create a temporary session with the provided ID to satisfy buildSessionSettings
	tempSession := &KubernetesSession{
		id:          sessionID,
		serviceName: fmt.Sprintf("agentapi-session-%s-svc", sessionID),
		request:     req,
	}
	settings := m.buildSessionSettings(ctx, tempSession, req, nil)
	return settings, nil
}
