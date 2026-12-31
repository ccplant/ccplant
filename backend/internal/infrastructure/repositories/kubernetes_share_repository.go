package repositories

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// ShareConfigMapName is the name of the ConfigMap storing session shares
	ShareConfigMapName = "agentapi-session-shares"
	// ShareConfigMapDataKey is the key in the ConfigMap data
	ShareConfigMapDataKey = "shares.json"
	// ShareSecretName is the Secret used for bearer share metadata.
	ShareSecretName = "agentapi-session-shares"
	// LabelShareSecret identifies a Secret containing session shares.
	LabelShareSecret = "agentapi.proxy/share-secret"
)

// shareDataJSON is the JSON structure stored in ConfigMap
type shareDataJSON struct {
	resourceVersion string
	secretExists    bool
	Shares          map[string]*shareJSON `json:"shares"`           // token -> share
	SessionToToken  map[string]string     `json:"session_to_token"` // sessionID -> token
}

// shareJSON is the JSON representation of a single share
type shareJSON struct {
	Owner       string                    `json:"owner,omitempty"`
	Scope       string                    `json:"scope,omitempty"`
	SessionTeam string                    `json:"session_team,omitempty"`
	Mode        entities.SessionShareMode `json:"mode,omitempty"`
	TeamID      string                    `json:"team_id,omitempty"`
	Token       string                    `json:"token"`
	SessionID   string                    `json:"session_id"`
	CreatedBy   string                    `json:"created_by"`
	CreatedAt   time.Time                 `json:"created_at"`
	ExpiresAt   *time.Time                `json:"expires_at,omitempty"`
}

// KubernetesShareRepository implements ShareRepository using a Kubernetes
// Secret. The legacy ConfigMap is read only as a migration fallback.
type KubernetesShareRepository struct {
	client    kubernetes.Interface
	namespace string
	mu        sync.Mutex
}

// NewKubernetesShareRepository creates a new KubernetesShareRepository
func NewKubernetesShareRepository(client kubernetes.Interface, namespace string) *KubernetesShareRepository {
	return &KubernetesShareRepository{
		client:    client,
		namespace: namespace,
	}
}

// Save persists a session share
func (r *KubernetesShareRepository) Save(ctx context.Context, share *entities.SessionShare, grant auth.ShareWriteGrant) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if share == nil {
		return portrepos.ErrShareConflict
	}

	// Load existing data
	data, err := r.loadData(ctx)
	if err != nil {
		return err
	}

	if !grant.Matches(ctx, share, data.SessionToToken[share.SessionID()]) || data.Shares[share.Token()] != nil {
		return portrepos.ErrShareConflict
	}
	target := grant.Target()
	// Remove old share if exists for this session
	if oldToken, exists := data.SessionToToken[share.SessionID()]; exists {
		old := data.Shares[oldToken]
		if old == nil || oldToken == "" || old.Token != oldToken || old.SessionID != share.SessionID() || (old.Owner != "" && (old.Owner != target.Owner || old.Scope != target.Scope || old.SessionTeam != target.Team)) {
			return portrepos.ErrShareConflict
		}
		delete(data.Shares, oldToken)
	}

	// Add new share
	data.Shares[share.Token()] = &shareJSON{
		Token: share.Token(), Owner: target.Owner, Scope: target.Scope, SessionTeam: target.Team,
		Mode:      share.Mode,
		TeamID:    share.TeamID,
		SessionID: share.SessionID(),
		CreatedBy: share.CreatedBy(),
		CreatedAt: share.CreatedAt(),
		ExpiresAt: share.ExpiresAt(),
	}
	data.SessionToToken[share.SessionID()] = share.Token()

	// Save data
	return r.saveData(ctx, data)
}

// FindByToken retrieves a share by its token
func (r *KubernetesShareRepository) FindByToken(req *http.Request, token string, grant auth.LegacyShareGrant) (*entities.SessionShare, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !grant.Matches(req, token) {
		return nil, portrepos.ErrShareNotFound
	}
	ctx := req.Context()
	data, err := r.loadData(ctx)
	if err != nil {
		return nil, fmt.Errorf("share not found for token")
	}

	sj, exists := data.Shares[token]
	if !exists || sj == nil || sj.Token != token || sj.Mode != "" || sj.SessionID == "" || data.SessionToToken[sj.SessionID] != token {
		return nil, fmt.Errorf("share not found for token")
	}

	share := entities.NewSessionShareWithToken(sj.Token, sj.SessionID, sj.CreatedBy, sj.CreatedAt, sj.ExpiresAt)
	share.Mode, share.TeamID = sj.Mode, sj.TeamID
	share.SessionOwner, share.SessionScope, share.SessionTeam = sj.Owner, sj.Scope, sj.SessionTeam
	return share, nil
}

func (r *KubernetesShareRepository) Runtime(req *http.Request, id string, g auth.ShareLookupGrant) (auth.ShareRuntimeGrant, bool) {
	if !g.Matches(req.Context(), id, entities.PermissionShareView) {
		return auth.ShareRuntimeGrant{}, false
	}
	row, err := r.find(req.Context(), id)
	if err != nil {
		return auth.ShareRuntimeGrant{}, false
	}
	return g.Runtime(req, row)
}
func (r *KubernetesShareRepository) FindBySessionID(ctx context.Context, id string, g auth.ShareLookupGrant) (*entities.SessionShare, error) {
	if !g.Matches(ctx, id, entities.PermissionShareRead) {
		return nil, portrepos.ErrShareNotFound
	}
	return r.settings(ctx, id, g)
}
func (r *KubernetesShareRepository) FindForChange(ctx context.Context, id string, g auth.ShareLookupGrant) (*entities.SessionShare, error) {
	if !g.Matches(ctx, id, entities.PermissionShareCreate) && !g.Matches(ctx, id, entities.PermissionShareUpdate) && !g.Matches(ctx, id, entities.PermissionShareRevoke) {
		return nil, portrepos.ErrShareNotFound
	}
	return r.settings(ctx, id, g)
}
func (r *KubernetesShareRepository) settings(ctx context.Context, id string, g auth.ShareLookupGrant) (*entities.SessionShare, error) {
	s, err := r.find(ctx, id)
	if err == nil && !g.AllowsSettingsRow(s) {
		return nil, portrepos.ErrShareNotFound
	}
	return s, err
}
func (r *KubernetesShareRepository) find(ctx context.Context, sessionID string) (*entities.SessionShare, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadData(ctx)
	if err != nil {
		return nil, err
	}

	token, exists := data.SessionToToken[sessionID]
	if !exists {
		return nil, portrepos.ErrShareNotFound
	}

	sj, exists := data.Shares[token]
	if !exists || sj == nil || sj.SessionID != sessionID || sj.Token != token || token == "" {
		return nil, portrepos.ErrShareNotFound
	}

	share := entities.NewSessionShareWithToken(sj.Token, sj.SessionID, sj.CreatedBy, sj.CreatedAt, sj.ExpiresAt)
	share.Mode, share.TeamID = sj.Mode, sj.TeamID
	share.SessionOwner, share.SessionScope, share.SessionTeam = sj.Owner, sj.Scope, sj.SessionTeam
	return share, nil
}

// Delete removes a share by session ID
func (r *KubernetesShareRepository) Delete(ctx context.Context, sessionID string, grant auth.ShareRevokeGrant) error {
	return r.remove(ctx, sessionID, func(token string) bool { return grant.Matches(ctx, sessionID, token) })
}
func (r *KubernetesShareRepository) CleanupSession(deleted portrepos.DeletedSession) error {
	if deleted.ID() == "" {
		return portrepos.ErrShareNotFound
	}
	return r.remove(context.Background(), deleted.ID(), func(string) bool { return true })
}
func (r *KubernetesShareRepository) remove(ctx context.Context, sessionID string, allowed func(string) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := r.loadData(ctx)
	if err != nil {
		return err
	}

	token, exists := data.SessionToToken[sessionID]
	if !exists {
		return portrepos.ErrShareNotFound
	}

	if !allowed(token) || data.Shares[token] == nil || data.Shares[token].Token != token || data.Shares[token].SessionID != sessionID {
		return portrepos.ErrShareConflict
	}
	delete(data.Shares, token)
	delete(data.SessionToToken, sessionID)

	return r.saveData(ctx, data)
}

// CleanupExpired removes all expired shares
func (r *KubernetesShareRepository) CleanupExpired() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	ctx := context.Background()
	data, err := r.loadData(ctx)
	if err != nil {
		// No data means no shares to clean up
		return 0, nil
	}

	toDelete, counts, valid := inspectShares(data, time.Now())
	if valid {
		log.Printf("[SHARE_INVENTORY] legacy_unexpired=%d legacy_no_expiry=%d legacy_expired=%d current_settings=%d",
			counts.unexpired, counts.permanent, counts.expired, counts.current)
	}

	if len(toDelete) == 0 {
		return 0, nil
	}

	for _, token := range toDelete {
		sj := data.Shares[token]
		if data.SessionToToken[sj.SessionID] == token {
			delete(data.SessionToToken, sj.SessionID)
		}
		delete(data.Shares, token)
	}

	if err := r.saveData(ctx, data); err != nil {
		return 0, err
	}

	return len(toDelete), nil
}

// loadData loads share data from ConfigMap
func (r *KubernetesShareRepository) loadData(ctx context.Context) (*shareDataJSON, error) {
	secret, secretErr := r.client.CoreV1().Secrets(r.namespace).Get(ctx, ShareSecretName, metav1.GetOptions{})
	if secretErr == nil {
		dataBytes, ok := secret.Data[ShareConfigMapDataKey]
		if !ok {
			return nil, fmt.Errorf("shares data key not found")
		}
		var data shareDataJSON
		if err := json.Unmarshal(dataBytes, &data); err != nil {
			return nil, fmt.Errorf("failed to unmarshal shares data: %w", err)
		}
		data.resourceVersion = secret.ResourceVersion
		data.secretExists = true
		return &data, nil
	}
	if !errors.IsNotFound(secretErr) {
		return nil, fmt.Errorf("failed to get shares secret: %w", secretErr)
	}
	// Migration compatibility for deployments created before shares were moved
	// out of a broadly readable ConfigMap.
	cm, err := r.client.CoreV1().ConfigMaps(r.namespace).Get(ctx, ShareConfigMapName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return &shareDataJSON{Shares: make(map[string]*shareJSON), SessionToToken: make(map[string]string)}, nil
		}
		return nil, fmt.Errorf("failed to get shares configmap: %w", err)
	}

	dataStr, ok := cm.Data[ShareConfigMapDataKey]
	if !ok {
		return nil, fmt.Errorf("shares data key not found")
	}

	var data shareDataJSON
	if err := json.Unmarshal([]byte(dataStr), &data); err != nil {
		return nil, fmt.Errorf("failed to unmarshal shares data: %w", err)
	}

	return &data, nil
}

// saveData saves share data to a Secret.
func (r *KubernetesShareRepository) saveData(ctx context.Context, data *shareDataJSON) error {
	dataBytes, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal shares data: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ShareSecretName,
			Namespace: r.namespace,
			Labels: map[string]string{
				LabelShareSecret: "true",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			ShareConfigMapDataKey: dataBytes,
		},
	}

	if !data.secretExists {
		_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	} else {
		secret.ResourceVersion = data.resourceVersion
		_, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, secret, metav1.UpdateOptions{})
	}
	if errors.IsConflict(err) || errors.IsAlreadyExists(err) {
		return portrepos.ErrShareConflict
	}
	return err
}
