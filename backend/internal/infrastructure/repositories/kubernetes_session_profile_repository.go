package repositories

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

const (
	LabelSessionProfile       = "agentapi.proxy/session-profile"
	LabelSessionProfileID     = "agentapi.proxy/session-profile-id"
	LabelSessionProfileScope  = "agentapi.proxy/session-profile-scope"
	LabelSessionProfileUserID = "agentapi.proxy/session-profile-user-id"
	// LabelSessionProfileTeamIDHash is the label key for hashed team ID
	LabelSessionProfileTeamIDHash = "agentapi.proxy/session-profile-team-id-hash"
	// AnnotationSessionProfileTeamID stores the original (unescaped) team ID
	AnnotationSessionProfileTeamID = "agentapi.proxy/session-profile-team-id"
	// SecretKeySessionProfile is the key in the Secret data for session profile JSON
	SecretKeySessionProfile = "session-profile.json"
	// SessionProfileSecretPrefix is the prefix for session profile Secret names
	SessionProfileSecretPrefix       = "agentapi-session-profile-"
	sessionProfileGraphRevisionKey   = "agentapi-session-profile-graph-revision"
	labelSessionProfileGraphRevision = "agentapi.proxy/session-profile-graph-revision"
	retainedSessionProfileVersions   = 3
)

// sessionProfileJSON is the JSON representation for storage
type sessionProfileJSON struct {
	ID                   string                   `json:"id"`
	Version              int                      `json:"version,omitempty"`
	Name                 string                   `json:"name"`
	Description          string                   `json:"description,omitempty"`
	UserID               string                   `json:"user_id"`
	Scope                entities.ResourceScope   `json:"scope,omitempty"`
	TeamID               string                   `json:"team_id,omitempty"`
	IsDefault            bool                     `json:"is_default,omitempty"`
	SelectorTags         map[string]string        `json:"selector_tags,omitempty"`
	SelectorRepositories []string                 `json:"selector_repositories,omitempty"`
	Config               sessionProfileConfigJSON `json:"config"`
	CreatedAt            time.Time                `json:"created_at"`
	UpdatedAt            time.Time                `json:"updated_at"`
	Versions             []sessionProfileJSON     `json:"versions,omitempty"`
}

type sessionProfileConfigJSON struct {
	SecretBindings         []entities.SecretBinding      `json:"secret_bindings,omitempty"`
	SettingsTeamID         string                        `json:"settings_team_id,omitempty"`
	CodexConnection        *connectionJSON               `json:"codex_connection,omitempty"`
	ClaudeConnection       *connectionJSON               `json:"claude_connection,omitempty"`
	PiConnection           *connectionJSON               `json:"pi_connection,omitempty"`
	Environment            map[string]string             `json:"environment,omitempty"`
	Tags                   map[string]string             `json:"tags,omitempty"`
	Pool                   string                        `json:"pool,omitempty"`
	InitialMessageTemplate string                        `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                        `json:"reuse_message_template,omitempty"`
	CommandWrapperTemplate string                        `json:"command_wrapper_template,omitempty"`
	SystemPrompt           string                        `json:"system_prompt,omitempty"`
	SystemPromptMode       string                        `json:"system_prompt_mode,omitempty"`
	Params                 *entities.SessionParams       `json:"params,omitempty"`
	ReuseSession           bool                          `json:"reuse_session,omitempty"`
	SandboxPolicyID        string                        `json:"sandbox_policy_id,omitempty"`
	SessionTTL             string                        `json:"session_ttl,omitempty"`
	UnsyncedFilePaths      []string                      `json:"unsynced_file_paths,omitempty"`
	SourceSessionProfileID string                        `json:"source_session_profile_id,omitempty"`
	CompatibleAPISecretID  string                        `json:"compatible_api_secret_id,omitempty"`
	CompatibleAPISecretIDs map[string]string             `json:"compatible_api_secret_ids,omitempty"`
	SecretKeys             map[string][]string           `json:"secret_keys,omitempty"`
	SecretIDs              []string                      `json:"secret_ids,omitempty"`
	AuthorizedTeamIDs      []string                      `json:"authorized_team_ids,omitempty"`
	APITokenRoles          []string                      `json:"api_token_roles,omitempty"`
	SlackPosting           *entities.SlackPostingPolicy  `json:"slack_posting,omitempty"`
	GitHubRepositories     []string                      `json:"github_repositories,omitempty"`
	Skills                 []string                      `json:"skills,omitempty"`
	PiPackages             []string                      `json:"pi_packages,omitempty"`
	Files                  []entities.ProfileFile        `json:"files,omitempty"`
	Repositories           []entities.ProfileRepository  `json:"repositories,omitempty"`
	MCPServers             map[string]*mcpServerJSON     `json:"mcp_servers,omitempty"`
	SessionState           *entities.SessionStateConfig  `json:"session_state,omitempty"`
	PolicyYAML             string                        `json:"policy_yaml,omitempty"`
	ACPCapabilities        *entities.ACPCapabilityConfig `json:"acp_capabilities,omitempty"`
}

// KubernetesSessionProfileRepository implements SessionProfileRepository using Kubernetes Secrets
type KubernetesSessionProfileRepository struct {
	client      kubernetes.Interface
	namespace   string
	mu          sync.RWMutex
	connections *KubernetesSettingsRepository
	atomicStore kvstore.Store
}

// NewLibSQLSessionProfileRepository enables graph-wide CAS for the libSQL
// backend while retaining the Kubernetes-shaped profile document format.
func NewLibSQLSessionProfileRepository(client kubernetes.Interface, namespace string, store kvstore.Store, registry ...*services.EncryptionServiceRegistry) *KubernetesSessionProfileRepository {
	repo := NewKubernetesSessionProfileRepository(client, namespace, registry...)
	repo.atomicStore = store
	return repo
}

func NewSessionProfileRepository(client kubernetes.Interface, namespace string, store kvstore.Store, registry ...*services.EncryptionServiceRegistry) *KubernetesSessionProfileRepository {
	if _, ok := store.(kvstore.AtomicMutator); ok {
		return NewLibSQLSessionProfileRepository(client, namespace, store, registry...)
	}
	return NewKubernetesSessionProfileRepository(client, namespace, registry...)
}

// NewKubernetesSessionProfileRepository creates a new KubernetesSessionProfileRepository
func NewKubernetesSessionProfileRepository(client kubernetes.Interface, namespace string, registry ...*services.EncryptionServiceRegistry) *KubernetesSessionProfileRepository {
	return &KubernetesSessionProfileRepository{
		client:      client,
		namespace:   namespace,
		connections: NewKubernetesSettingsRepository(client, namespace, registry...),
	}
}

func sessionProfileSecretName(id string) string {
	return SessionProfileSecretPrefix + id
}

// Create creates a new session profile
func (r *KubernetesSessionProfileRepository) Create(ctx context.Context, profile *entities.SessionProfile, grant auth.ProfileCreateGrant) error {
	if !grant.Matches(ctx, profile) || !auth.PostingChangeAllowed(ctx, profile, nil, "") {
		return kvstore.ErrAccessDenied
	}
	return r.create(ctx, profile, nil)
}

func (r *KubernetesSessionProfileRepository) Copy(ctx context.Context, source, destination *entities.SessionProfile, grant auth.ProfileCopyGrant) error {
	if !grant.Matches(ctx, source, destination) || destination.Config().SlackPosting() != nil {
		return kvstore.ErrAccessDenied
	}
	target := auth.ProfileUpdateTarget(source)
	return r.create(ctx, destination, &target)
}

func (r *KubernetesSessionProfileRepository) create(ctx context.Context, profile *entities.SessionProfile, source *auth.ProfileWriteTarget) error {
	if err := profile.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.atomicStore != nil {
		return r.createAtomically(ctx, profile, source)
	}

	secretName := sessionProfileSecretName(profile.ID())
	_, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("session profile already exists: %s", profile.ID())
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to check session profile existence: %w", err)
	}

	if source != nil {
		current, err := r.loadProfileJSON(ctx, source.ID)
		if err != nil {
			return err
		}
		if !source.Matches(profileStoredTarget(current)) {
			return portrepos.ErrSessionProfileGraphConflict
		}
	}
	return r.saveProfile(ctx, profile)
}

func (r *KubernetesSessionProfileRepository) createAtomically(ctx context.Context, profile *entities.SessionProfile, source *auth.ProfileWriteTarget) error {
	mutator := r.atomicStore.(kvstore.AtomicMutator)
	for attempt := 0; attempt < 4; attempt++ {
		revision, profiles, err := r.graphSnapshot(ctx)
		if err != nil {
			return err
		}
		sourceMatches := source == nil
		for _, existing := range profiles {
			if source != nil && source.Matches(auth.ProfileUpdateTarget(existing)) {
				sourceMatches = true
			}
			if existing.ID() == profile.ID() {
				return fmt.Errorf("session profile already exists: %s", profile.ID())
			}
		}
		if !sourceMatches {
			return portrepos.ErrSessionProfileGraphConflict
		}
		if err := validateSessionProfileGraph(profiles, profile); err != nil {
			return err
		}
		secret, err := r.buildProfileSecret(ctx, profile)
		if err != nil {
			return err
		}
		profileRecord, err := secretToRecord(secret, 0)
		if err != nil {
			return err
		}
		mutations := []kvstore.Mutation{
			{Type: kvstore.MutationCreate, Record: profileRecord},
			{Type: kvstore.MutationUpdate, Record: revision},
		}
		if _, err := mutator.ApplyAtomically(ctx, mutations); err != nil {
			if stderrors.Is(err, kvstore.ErrConflict) {
				continue
			}
			return fmt.Errorf("atomically create session profile: %w", err)
		}
		return nil
	}
	return portrepos.ErrSessionProfileGraphConflict
}

// Get retrieves a session profile by ID
func (r *KubernetesSessionProfileRepository) Get(ctx context.Context, id string) (*entities.SessionProfile, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.loadProfile(ctx, id)
}

// GetVersion retrieves the current or a retained immutable profile revision.
func (r *KubernetesSessionProfileRepository) GetVersion(ctx context.Context, id string, version int) (*entities.SessionProfile, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	pj, err := r.loadProfileJSON(ctx, id)
	if err != nil {
		return nil, err
	}
	selected := findSessionProfileVersion(pj, version)
	if selected == nil {
		return nil, entities.ErrSessionProfileNotFound{ID: fmt.Sprintf("%s@%d", id, version)}
	}
	return r.decodeProfile(ctx, selected)
}

// ListVersions returns the current revision followed by retained revisions,
// newest first.
func (r *KubernetesSessionProfileRepository) ListVersions(ctx context.Context, id string) ([]*entities.SessionProfile, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	pj, err := r.loadProfileJSON(ctx, id)
	if err != nil {
		return nil, err
	}
	versions := make([]sessionProfileJSON, 0, 1+len(pj.Versions))
	current := profileVersionSnapshot(*pj)
	versions = append(versions, current)
	versions = append(versions, pj.Versions...)
	result := make([]*entities.SessionProfile, 0, len(versions))
	for i := range versions {
		profile, decodeErr := r.decodeProfile(ctx, &versions[i])
		if decodeErr != nil {
			return nil, decodeErr
		}
		result = append(result, profile)
	}
	return result, nil
}

// List retrieves session profiles matching the filter
func (r *KubernetesSessionProfileRepository) List(ctx context.Context, filter portrepos.SessionProfileFilter) ([]*entities.SessionProfile, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	profiles, err := r.loadProfiles(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("failed to load session profiles: %w", err)
	}

	var result []*entities.SessionProfile
	for _, p := range profiles {
		if filter.UserID != "" && p.UserID() != filter.UserID {
			continue
		}
		if filter.Scope != "" && p.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && p.TeamID() != filter.TeamID {
			continue
		}
		if len(filter.TeamIDs) > 0 && p.Scope() == entities.ScopeTeam {
			teamMatch := false
			for _, teamID := range filter.TeamIDs {
				if p.TeamID() == teamID {
					teamMatch = true
					break
				}
			}
			if !teamMatch {
				continue
			}
		}
		result = append(result, p)
	}

	return result, nil
}

// DetachSettingsSecret revokes assignments after authorization to delete the
// Settings Secret. A team Secret can be assigned to another user's profile.
func (r *KubernetesSessionProfileRepository) DetachSettingsSecret(ctx context.Context, owner, id string, grant auth.ProfileSecretDetachGrant) error {
	if !grant.Matches(ctx, owner, id) {
		return kvstore.ErrAccessDenied
	}
	return r.detachSettingsSecret(ctx, owner, id)
}

func (r *KubernetesSessionProfileRepository) detachSettingsSecret(ctx context.Context, owner, id string) error {
	ctx = authzscope.WithoutPrincipal(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()

	profiles, err := r.loadProfiles(ctx, portrepos.SessionProfileFilter{})
	if err != nil {
		return err
	}
	for _, profile := range profiles {
		config := profile.Config()
		if entities.SlackPostingSettingsOwner(profile, config) != owner || !config.DetachSecret(id) {
			continue
		}
		for attempt := 0; ; attempt++ {
			profile.SetConfig(config)
			expected := auth.ProfileUpdateTarget(profile)
			err = r.updateLocked(ctx, profile, profile.Version(), func(stored auth.ProfileWriteTarget) bool {
				return expected.Matches(stored)
			})
			var notFound entities.ErrSessionProfileNotFound
			if err == nil || stderrors.As(err, &notFound) || apierrors.IsNotFound(err) {
				break
			}
			if !stderrors.Is(err, portrepos.ErrSessionProfileGraphConflict) || attempt == 3 {
				return err
			}
			profile, err = r.loadProfile(ctx, profile.ID())
			if stderrors.As(err, &notFound) {
				break
			}
			if err != nil {
				return err
			}
			config = profile.Config()
			if entities.SlackPostingSettingsOwner(profile, config) != owner || !config.DetachSecret(id) {
				break
			}
		}
	}
	return nil
}

// Update updates an existing session profile
func (r *KubernetesSessionProfileRepository) Update(ctx context.Context, profile *entities.SessionProfile, grant auth.ProfileWriteGrant) error {
	if profile == nil || !grant.Matches(ctx, auth.ProfileUpdateTarget(profile)) {
		return kvstore.ErrAccessDenied
	}
	return r.updateProfile(ctx, profile, func(target auth.ProfileWriteTarget) bool {
		return grant.Matches(ctx, target)
	})
}

func (r *KubernetesSessionProfileRepository) updateProfile(ctx context.Context, profile *entities.SessionProfile, matches func(auth.ProfileWriteTarget) bool) error {
	if err := profile.Validate(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updateLocked(ctx, profile, 0, matches)
}

func (r *KubernetesSessionProfileRepository) updateLocked(ctx context.Context, profile *entities.SessionProfile, expectedVersion int, matches func(auth.ProfileWriteTarget) bool) error {
	if r.atomicStore != nil {
		return r.updateAtomically(ctx, profile, expectedVersion, matches)
	}

	secretName := sessionProfileSecretName(profile.ID())
	_, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return entities.ErrSessionProfileNotFound{ID: profile.ID()}
		}
		return fmt.Errorf("failed to get session profile: %w", err)
	}

	profile.SetUpdatedAt(time.Now())
	replacement, err := r.buildVersionedProfileSecret(ctx, profile, secretName, expectedVersion, matches)
	if err != nil {
		return err
	}
	return r.replaceProfileSecret(ctx, replacement)
}

// Rollback restores a retained revision as a new monotonically increasing
// current version. Ownership always comes from the current profile.
func (r *KubernetesSessionProfileRepository) Rollback(ctx context.Context, id string, version int, grant auth.ProfileRollbackGrant) (*entities.SessionProfile, error) {
	return r.rollback(ctx, id, version, func(target auth.ProfileWriteTarget) bool {
		return grant.Matches(ctx, target, version)
	})
}

func (r *KubernetesSessionProfileRepository) rollback(ctx context.Context, id string, version int, matches func(auth.ProfileWriteTarget) bool) (*entities.SessionProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	current, err := r.loadProfileJSON(ctx, id)
	if err != nil {
		return nil, err
	}
	if matches != nil && !matches(profileStoredTarget(current)) {
		return nil, portrepos.ErrSessionProfileGraphConflict
	}
	target := findSessionProfileVersion(current, version)
	if target == nil || normalizeSessionProfileVersion(current.Version) == version {
		return nil, entities.ErrSessionProfileNotFound{ID: fmt.Sprintf("%s@%d", id, version)}
	}
	rolled, err := r.decodeProfile(ctx, target)
	if err != nil {
		return nil, err
	}
	rolled.SetOwnership(current.Scope, current.UserID, current.TeamID)
	rolled.SetCreatedAt(current.CreatedAt)
	rolled.SetVersion(normalizeSessionProfileVersion(current.Version))
	profiles, err := r.loadProfiles(ctx, portrepos.SessionProfileFilter{})
	if err != nil {
		return nil, err
	}
	if err := validateSessionProfileGraph(profiles, rolled); err != nil {
		return nil, fmt.Errorf("%w: %v", portrepos.ErrSessionProfileGraphConflict, err)
	}
	if err := r.updateLocked(ctx, rolled, rolled.Version(), matches); err != nil {
		return nil, err
	}
	return rolled, nil
}

func (r *KubernetesSessionProfileRepository) TransferOwnership(ctx context.Context, id string, expected, target portrepos.ResourceOwnership, grant auth.ProfileTransferGrant) error {
	return r.transferOwnership(ctx, id, expected, target, func(source *entities.SessionProfile) bool {
		return grant.Matches(ctx, source, target.Scope, target.OwnerID, target.TeamID)
	})
}

func (r *KubernetesSessionProfileRepository) transferOwnership(ctx context.Context, id string, expected, target portrepos.ResourceOwnership, allowed func(*entities.SessionProfile) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var revision kvstore.Record
	var profiles []*entities.SessionProfile
	if r.atomicStore != nil {
		var err error
		revision, profiles, err = r.graphSnapshot(ctx)
		if err != nil {
			return err
		}
	}
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, sessionProfileSecretName(id), metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return entities.ErrSessionProfileNotFound{ID: id}
		}
		return fmt.Errorf("failed to get session profile for ownership transfer: %w", err)
	}
	var stored sessionProfileJSON
	if err := json.Unmarshal(secret.Data[SecretKeySessionProfile], &stored); err != nil {
		return fmt.Errorf("failed to decode session profile for ownership transfer: %w", err)
	}
	if teamID := secret.Annotations[AnnotationSessionProfileTeamID]; teamID != "" {
		stored.TeamID = teamID
	}
	if allowed != nil && !allowed(r.jsonToEntity(&stored)) {
		return kvstore.ErrAccessDenied
	}
	if stored.Scope == "" {
		stored.Scope = entities.ScopeUser
	}
	if stored.Scope != expected.Scope || stored.UserID != expected.OwnerID || stored.TeamID != expected.TeamID {
		return portrepos.ErrResourceOwnershipConflict
	}
	if len(stored.Config.SecretBindings) > 0 {
		return portrepos.ErrResourceOwnershipConflict
	}
	if expected.Scope == entities.ScopeUser && target.Scope == entities.ScopeTeam {
		stored.Config.SecretIDs = nil
		stored.Config.SecretKeys = nil
		stored.Config.CompatibleAPISecretID = ""
		stored.Config.CompatibleAPISecretIDs = nil
	}
	// Revisions from the previous ownership boundary may contain write-only
	// credentials and personal Secret references. They must not become
	// restorable by the target owner.
	stored.Versions = nil
	stored.Version = normalizeSessionProfileVersion(stored.Version) + 1
	stored.Scope, stored.UserID, stored.TeamID, stored.UpdatedAt = target.Scope, target.OwnerID, target.TeamID, time.Now()
	if target.Scope != entities.ScopeTeam {
		stored.TeamID = ""
	}
	candidate := r.jsonToEntity(&stored)
	if r.atomicStore == nil {
		profiles, err = r.loadProfiles(ctx, portrepos.SessionProfileFilter{})
		if err != nil {
			return err
		}
	}
	if err := validateSessionProfileGraph(profiles, candidate); err != nil {
		return fmt.Errorf("%w: %v", portrepos.ErrSessionProfileGraphConflict, err)
	}
	data, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	secret.Data[SecretKeySessionProfile] = data
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[LabelSessionProfileScope], secret.Labels[LabelSessionProfileUserID] = string(stored.Scope), stored.UserID
	delete(secret.Labels, LabelSessionProfileTeamIDHash)
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	delete(secret.Annotations, AnnotationSessionProfileTeamID)
	if stored.TeamID != "" {
		secret.Labels[LabelSessionProfileTeamIDHash] = services.HashTeamID(stored.TeamID)
		secret.Annotations[AnnotationSessionProfileTeamID] = stored.TeamID
	}
	ctx = authzscope.WithOwnershipTransfer(ctx)
	if r.atomicStore != nil {
		version, err := strconv.ParseInt(secret.ResourceVersion, 10, 64)
		if err != nil {
			return fmt.Errorf("parse session profile resource version: %w", err)
		}
		record, err := secretToRecord(secret, version)
		if err != nil {
			return err
		}
		_, err = r.atomicStore.(kvstore.AtomicMutator).ApplyAtomically(ctx, []kvstore.Mutation{
			{Type: kvstore.MutationUpdate, Record: record},
			{Type: kvstore.MutationUpdate, Record: revision},
		})
		if stderrors.Is(err, kvstore.ErrConflict) {
			return portrepos.ErrResourceOwnershipConflict
		}
		return err
	}
	if _, err := r.client.CoreV1().Secrets(r.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		if apierrors.IsConflict(err) {
			return portrepos.ErrResourceOwnershipConflict
		}
		return fmt.Errorf("failed to transfer session profile ownership: %w", err)
	}
	return nil
}

func (r *KubernetesSessionProfileRepository) updateAtomically(ctx context.Context, profile *entities.SessionProfile, expectedVersion int, matches func(auth.ProfileWriteTarget) bool) error {
	mutator, ok := r.atomicStore.(kvstore.AtomicMutator)
	if !ok {
		return stderrors.New("libSQL session profile repository requires atomic KV updates")
	}
	for attempt := 0; attempt < 4; attempt++ {
		revision, profiles, err := r.graphSnapshot(ctx)
		if err != nil {
			return err
		}
		if err := validateSessionProfileGraph(profiles, profile); err != nil {
			return fmt.Errorf("%w: %v", portrepos.ErrSessionProfileGraphConflict, err)
		}

		secretName := sessionProfileSecretName(profile.ID())
		existing, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return entities.ErrSessionProfileNotFound{ID: profile.ID()}
			}
			return fmt.Errorf("failed to get session profile: %w", err)
		}
		profile.SetUpdatedAt(time.Now())
		secret, err := r.buildVersionedProfileSecret(ctx, profile, secretName, expectedVersion, matches)
		if err != nil {
			return err
		}
		if secret.ResourceVersion != existing.ResourceVersion {
			continue
		}
		value, err := json.Marshal(secret)
		if err != nil {
			return err
		}
		version, err := strconv.ParseInt(existing.ResourceVersion, 10, 64)
		if err != nil {
			return fmt.Errorf("parse session profile resource version: %w", err)
		}
		profileRecord := kvstore.Record{Kind: kvstore.KindSecret, Namespace: r.namespace, Key: secretName, Labels: secret.Labels, Value: value, Version: version}
		mutations := []kvstore.Mutation{
			{Type: kvstore.MutationUpdate, Record: profileRecord},
			{Type: kvstore.MutationUpdate, Record: revision},
		}
		if _, err := mutator.ApplyAtomically(ctx, mutations); err != nil {
			if stderrors.Is(err, kvstore.ErrConflict) {
				continue
			}
			return fmt.Errorf("atomically update session profile graph: %w", err)
		}
		return nil
	}
	return portrepos.ErrSessionProfileGraphConflict
}

func (r *KubernetesSessionProfileRepository) graphSnapshot(ctx context.Context) (kvstore.Record, []*entities.SessionProfile, error) {
	for attempt := 0; attempt < 4; attempt++ {
		revision, err := r.graphRevision(ctx)
		if err != nil {
			return kvstore.Record{}, nil, err
		}
		profiles, err := r.loadProfiles(ctx, portrepos.SessionProfileFilter{})
		if err != nil {
			return kvstore.Record{}, nil, err
		}
		current, err := r.atomicStore.Get(ctx, revision.Kind, revision.Namespace, revision.Key)
		if err != nil {
			return kvstore.Record{}, nil, err
		}
		if current.Version == revision.Version {
			return current, profiles, nil
		}
	}
	return kvstore.Record{}, nil, portrepos.ErrSessionProfileGraphConflict
}

func (r *KubernetesSessionProfileRepository) graphRevision(ctx context.Context) (kvstore.Record, error) {
	record, err := r.atomicStore.Get(ctx, kvstore.KindConfigMap, r.namespace, sessionProfileGraphRevisionKey)
	if err == nil {
		return record, nil
	}
	if !stderrors.Is(err, kvstore.ErrNotFound) {
		return kvstore.Record{}, err
	}
	labels := map[string]string{labelSessionProfileGraphRevision: "true"}
	object := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: sessionProfileGraphRevisionKey, Namespace: r.namespace, Labels: labels}, Data: map[string]string{"revision": "0"}}
	value, marshalErr := json.Marshal(object)
	if marshalErr != nil {
		return kvstore.Record{}, marshalErr
	}
	record = kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: sessionProfileGraphRevisionKey, Labels: labels, Value: value}
	created, createErr := r.atomicStore.Create(ctx, record)
	if stderrors.Is(createErr, kvstore.ErrConflict) {
		return r.atomicStore.Get(ctx, record.Kind, record.Namespace, record.Key)
	}
	return created, createErr
}

func validateSessionProfileGraph(profiles []*entities.SessionProfile, candidate *entities.SessionProfile) error {
	byID := make(map[string]*entities.SessionProfile, len(profiles))
	for _, profile := range profiles {
		byID[profile.ID()] = profile
	}
	byID[candidate.ID()] = candidate
	for _, profile := range byID {
		visited := map[string]struct{}{profile.ID(): {}}
		current := profile
		currentConfig := current.Config()
		for sourceID := currentConfig.SourceSessionProfileID(); sourceID != ""; sourceID = currentConfig.SourceSessionProfileID() {
			if _, seen := visited[sourceID]; seen {
				return fmt.Errorf("session profile source contains a cyclic reference")
			}
			visited[sourceID] = struct{}{}
			source, exists := byID[sourceID]
			if !exists {
				return entities.ErrSessionProfileNotFound{ID: sourceID}
			}
			if !sessionProfileInheritanceEdgeAllowed(source, current) {
				return fmt.Errorf("session profile source belongs to another tenant")
			}
			current = source
			currentConfig = current.Config()
		}
	}
	return nil
}

func sessionProfileInheritanceEdgeAllowed(source, child *entities.SessionProfile) bool {
	switch child.Scope() {
	case entities.ScopeUser:
		return (source.Scope() == entities.ScopeUser && source.UserID() == child.UserID()) ||
			(source.Scope() == entities.ScopeTeam && source.TeamID() != "")
	case entities.ScopeTeam:
		return source.Scope() == entities.ScopeTeam && source.TeamID() == child.TeamID()
	default:
		return false
	}
}

// Delete removes a session profile by ID
func (r *KubernetesSessionProfileRepository) Delete(ctx context.Context, id string, grant auth.ProfileDeleteGrant) error {
	return r.delete(ctx, id, func(target auth.ProfileWriteTarget) bool {
		return grant.Matches(ctx, target)
	})
}

func (r *KubernetesSessionProfileRepository) delete(ctx context.Context, id string, matches func(auth.ProfileWriteTarget) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.atomicStore != nil {
		return r.deleteAtomically(ctx, id, matches)
	}

	secretName := sessionProfileSecretName(id)
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return entities.ErrSessionProfileNotFound{ID: id}
	}
	if err != nil {
		return err
	}
	if err := matchProfileDeletion(secret, matches); err != nil {
		return err
	}
	err = r.client.CoreV1().Secrets(r.namespace).Delete(ctx, secretName, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{ResourceVersion: &secret.ResourceVersion},
	})
	if apierrors.IsConflict(err) {
		return portrepos.ErrSessionProfileGraphConflict
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			return entities.ErrSessionProfileNotFound{ID: id}
		}
		return fmt.Errorf("failed to delete session profile secret: %w", err)
	}

	return nil
}

func matchProfileDeletion(secret *corev1.Secret, matches func(auth.ProfileWriteTarget) bool) error {
	var stored sessionProfileJSON
	if err := json.Unmarshal(secret.Data[SecretKeySessionProfile], &stored); err != nil {
		return err
	}
	if matches != nil && !matches(profileSecretTarget(secret, &stored)) {
		return portrepos.ErrSessionProfileGraphConflict
	}
	return nil
}

func (r *KubernetesSessionProfileRepository) deleteAtomically(ctx context.Context, id string, matches func(auth.ProfileWriteTarget) bool) error {
	mutator := r.atomicStore.(kvstore.AtomicMutator)
	for attempt := 0; attempt < 4; attempt++ {
		revision, profiles, err := r.graphSnapshot(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, profile := range profiles {
			if profile.ID() == id {
				found = true
				continue
			}
			cfg := profile.Config()
			if cfg.SourceSessionProfileID() == id {
				return fmt.Errorf("%w: session profile is referenced by %s", portrepos.ErrSessionProfileGraphConflict, profile.ID())
			}
		}
		if !found {
			return entities.ErrSessionProfileNotFound{ID: id}
		}
		secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, sessionProfileSecretName(id), metav1.GetOptions{})
		if err != nil {
			return err
		}
		if err := matchProfileDeletion(secret, matches); err != nil {
			return err
		}
		version, err := strconv.ParseInt(secret.ResourceVersion, 10, 64)
		if err != nil {
			return err
		}
		profileRecord := kvstore.Record{Kind: kvstore.KindSecret, Namespace: r.namespace, Key: secret.Name, Labels: secret.Labels, Version: version}
		mutations := []kvstore.Mutation{
			{Type: kvstore.MutationDelete, Record: profileRecord},
			{Type: kvstore.MutationUpdate, Record: revision},
		}
		if _, err := mutator.ApplyAtomically(ctx, mutations); err != nil {
			if stderrors.Is(err, kvstore.ErrConflict) {
				continue
			}
			return fmt.Errorf("atomically delete session profile: %w", err)
		}
		return nil
	}
	return portrepos.ErrSessionProfileGraphConflict
}

func secretToRecord(secret *corev1.Secret, version int64) (kvstore.Record, error) {
	value, err := json.Marshal(secret)
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindSecret, Namespace: secret.Namespace, Key: secret.Name, Labels: secret.Labels, Value: value, Version: version}, nil
}

func (r *KubernetesSessionProfileRepository) loadProfile(ctx context.Context, id string) (*entities.SessionProfile, error) {
	pj, err := r.loadProfileJSON(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.decodeProfile(ctx, pj)
}

func (r *KubernetesSessionProfileRepository) loadProfileJSON(ctx context.Context, id string) (*sessionProfileJSON, error) {
	secretName := sessionProfileSecretName(id)
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, entities.ErrSessionProfileNotFound{ID: id}
		}
		return nil, fmt.Errorf("failed to get session profile secret: %w", err)
	}

	data, ok := secret.Data[SecretKeySessionProfile]
	if !ok {
		return nil, fmt.Errorf("session profile secret missing data key: %s", SecretKeySessionProfile)
	}

	var pj sessionProfileJSON
	if err := json.Unmarshal(data, &pj); err != nil {
		return nil, fmt.Errorf("failed to unmarshal session profile: %w", err)
	}

	// Restore team ID from annotation if present
	if annotationTeamID, ok := secret.Annotations[AnnotationSessionProfileTeamID]; ok && annotationTeamID != "" {
		pj.TeamID = annotationTeamID
	}

	pj.Version = normalizeSessionProfileVersion(pj.Version)
	return &pj, nil
}

// loadProfiles pushes ownership filters into the persistence query. Session
// launch calls List for every request, so loading every profile in the cluster
// here made trigger latency proportional to the total KV record count.
func (r *KubernetesSessionProfileRepository) loadProfiles(ctx context.Context, filter portrepos.SessionProfileFilter) ([]*entities.SessionProfile, error) {
	selectors := []string{fmt.Sprintf("%s=true", LabelSessionProfile)}
	if filter.UserID != "" {
		selectors = append(selectors, fmt.Sprintf("%s=%s", LabelSessionProfileUserID, sanitizeLabelValue(filter.UserID)))
	}
	if filter.Scope != "" {
		selectors = append(selectors, fmt.Sprintf("%s=%s", LabelSessionProfileScope, filter.Scope))
	}
	if filter.TeamID != "" {
		selectors = append(selectors, fmt.Sprintf("%s=%s", LabelSessionProfileTeamIDHash, services.HashTeamID(filter.TeamID)))
	}
	secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: strings.Join(selectors, ","),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list session profile secrets: %w", err)
	}

	result := make([]*entities.SessionProfile, 0, len(secrets.Items))
	for _, secret := range secrets.Items {
		data, ok := secret.Data[SecretKeySessionProfile]
		if !ok {
			continue
		}

		var pj sessionProfileJSON
		if err := json.Unmarshal(data, &pj); err != nil {
			continue
		}

		if annotationTeamID, ok := secret.Annotations[AnnotationSessionProfileTeamID]; ok && annotationTeamID != "" {
			pj.TeamID = annotationTeamID
		}

		profile, err := r.decodeProfile(ctx, &pj)
		if err != nil {
			return nil, err
		}
		result = append(result, profile)
	}

	return result, nil
}

func (r *KubernetesSessionProfileRepository) saveProfile(ctx context.Context, profile *entities.SessionProfile) error {
	secret, err := r.buildProfileSecret(ctx, profile)
	if err != nil {
		return err
	}
	_, err = r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create session profile secret: %w", err)
	}
	return nil
}

func (r *KubernetesSessionProfileRepository) replaceProfileSecret(ctx context.Context, replacement *corev1.Secret) error {
	existing, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, replacement.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get existing secret: %w", err)
	}
	if replacement.ResourceVersion != "" && existing.ResourceVersion != replacement.ResourceVersion {
		return portrepos.ErrSessionProfileGraphConflict
	}
	ownershipChanged := sessionProfileOwnershipChanged(existing, replacement)
	existing.Data = replacement.Data
	existing.Labels = replacement.Labels
	existing.Annotations = replacement.Annotations
	updateCtx := ctx
	if ownershipChanged {
		// The encrypted KV boundary requires ownership changes to be explicit.
		updateCtx = authzscope.WithOwnershipTransfer(ctx)
	}
	if _, err = r.client.CoreV1().Secrets(r.namespace).Update(updateCtx, existing, metav1.UpdateOptions{}); err != nil {
		if apierrors.IsConflict(err) {
			return portrepos.ErrSessionProfileGraphConflict
		}
		return fmt.Errorf("failed to update session profile secret: %w", err)
	}
	return nil
}

func (r *KubernetesSessionProfileRepository) buildVersionedProfileSecret(ctx context.Context, profile *entities.SessionProfile, secretName string, expectedVersion int, matches func(auth.ProfileWriteTarget) bool) (*corev1.Secret, error) {
	existing, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get existing session profile: %w", err)
	}
	var stored sessionProfileJSON
	if err := json.Unmarshal(existing.Data[SecretKeySessionProfile], &stored); err != nil {
		return nil, fmt.Errorf("failed to decode existing session profile: %w", err)
	}
	stored.Version = normalizeSessionProfileVersion(stored.Version)
	if matches != nil && !matches(profileSecretTarget(existing, &stored)) {
		return nil, portrepos.ErrSessionProfileGraphConflict
	}
	if !auth.PostingChangeAllowed(ctx, profile, stored.Config.SlackPosting, stored.Config.SettingsTeamID) {
		return nil, kvstore.ErrAccessDenied
	}
	if expectedVersion != 0 && stored.Version != expectedVersion {
		return nil, portrepos.ErrSessionProfileGraphConflict
	}
	profile.SetVersion(stored.Version + 1)
	replacement, err := r.buildProfileSecret(ctx, profile)
	if err != nil {
		return nil, err
	}
	replacement.ResourceVersion = existing.ResourceVersion
	var next sessionProfileJSON
	if err := json.Unmarshal(replacement.Data[SecretKeySessionProfile], &next); err != nil {
		return nil, fmt.Errorf("failed to decode replacement session profile: %w", err)
	}
	history := make([]sessionProfileJSON, 0, retainedSessionProfileVersions)
	history = append(history, profileVersionSnapshot(stored))
	for _, previous := range stored.Versions {
		if len(history) == retainedSessionProfileVersions {
			break
		}
		history = append(history, profileVersionSnapshot(previous))
	}
	next.Versions = history
	data, err := json.Marshal(&next)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal versioned session profile: %w", err)
	}
	replacement.Data[SecretKeySessionProfile] = data
	return replacement, nil
}

func profileSecretTarget(secret *corev1.Secret, profile *sessionProfileJSON) auth.ProfileWriteTarget {
	target := profileStoredTarget(profile)
	if teamID := secret.Annotations[AnnotationSessionProfileTeamID]; teamID != "" {
		target.Scope = authzscope.ResourceScope(string(profile.Scope), profile.UserID, teamID)
	}
	return target
}

func profileStoredTarget(profile *sessionProfileJSON) auth.ProfileWriteTarget {
	return auth.ProfileWriteTarget{
		ID: profile.ID, OwnerID: profile.UserID, Scope: authzscope.ResourceScope(string(profile.Scope), profile.UserID, profile.TeamID),
		Version: normalizeSessionProfileVersion(profile.Version), CreatedAt: profile.CreatedAt,
	}
}

func normalizeSessionProfileVersion(version int) int {
	if version < 1 {
		return 1
	}
	return version
}

func profileVersionSnapshot(profile sessionProfileJSON) sessionProfileJSON {
	profile.Version = normalizeSessionProfileVersion(profile.Version)
	profile.Versions = nil
	return profile
}

func findSessionProfileVersion(profile *sessionProfileJSON, version int) *sessionProfileJSON {
	if profile == nil || version < 1 {
		return nil
	}
	if normalizeSessionProfileVersion(profile.Version) == version {
		current := profileVersionSnapshot(*profile)
		return &current
	}
	for i := range profile.Versions {
		if normalizeSessionProfileVersion(profile.Versions[i].Version) == version {
			selected := profileVersionSnapshot(profile.Versions[i])
			return &selected
		}
	}
	return nil
}

func sessionProfileOwnershipChanged(existing, replacement *corev1.Secret) bool {
	for _, key := range []string{
		LabelSessionProfileScope,
		LabelSessionProfileUserID,
		LabelSessionProfileTeamIDHash,
	} {
		if existing.Labels[key] != replacement.Labels[key] {
			return true
		}
	}
	return false
}

func (r *KubernetesSessionProfileRepository) buildProfileSecret(ctx context.Context, profile *entities.SessionProfile) (*corev1.Secret, error) {
	profile.SetVersion(profile.Version())
	pj := r.entityToJSON(profile)
	cfg := profile.Config()
	pj.Config.SecretBindings = cfg.SecretBindings
	pj.Config.Environment = maps.Clone(pj.Config.Environment)
	for _, m := range pj.Config.MCPServers {
		m.Env = maps.Clone(m.Env)
		m.Headers = maps.Clone(m.Headers)
	}
	for _, b := range cfg.SecretBindings {
		switch b.Kind {
		case "credential":
			switch b.Name {
			case "codex_api_key":
				v := cfg.CodexConnection()
				if v == nil {
					return nil, entities.ErrInvalidBinding
				}
				v.APIKey = ""
				cfg.SetCodexConnection(v)
			case "claude_api_key":
				v := cfg.ClaudeConnection()
				if v == nil {
					return nil, entities.ErrInvalidBinding
				}
				v.APIKey = ""
				cfg.SetClaudeConnection(v)
			case "pi_api_key":
				v := cfg.PiConnection()
				if v == nil {
					return nil, entities.ErrInvalidBinding
				}
				v.APIKey = ""
				cfg.SetPiConnection(v)
			default:
				return nil, entities.ErrInvalidBinding
			}
		case "env":
			delete(pj.Config.Environment, b.Name)
		case "mcp_env", "mcp_header":
			m := pj.Config.MCPServers[b.Server]
			if m == nil {
				return nil, entities.ErrInvalidBinding
			}
			if b.Kind == "mcp_env" {
				delete(m.Env, b.Name)
			} else {
				delete(m.Headers, b.Name)
			}
		case "file":
			for i, f := range pj.Config.Files {
				if f.Path == b.Name {
					pj.Config.Files[i].Content = ""
				}
			}
		}
	}
	for _, c := range []*modelprovider.Connection{cfg.CodexConnection(), cfg.ClaudeConnection(), cfg.PiConnection()} {
		if c != nil && c.APIKey != "" {
			svc := r.connections.encryptionSvc()
			if svc == nil || svc.Algorithm() == "noop" {
				return nil, fmt.Errorf("encryption must be configured to store session profile API keys")
			}
		}
	}
	var err error
	pj.Config.CodexConnection, err = r.connections.encodeConnection(ctx, cfg.CodexConnection())
	if err != nil {
		return nil, err
	}
	pj.Config.ClaudeConnection, err = r.connections.encodeConnection(ctx, cfg.ClaudeConnection())
	if err != nil {
		return nil, err
	}
	pj.Config.PiConnection, err = r.connections.encodeConnection(ctx, cfg.PiConnection())
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(pj)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal session profile: %w", err)
	}

	secretName := sessionProfileSecretName(profile.ID())
	labels := map[string]string{
		LabelSessionProfile:       "true",
		LabelSessionProfileID:     profile.ID(),
		LabelSessionProfileScope:  string(profile.Scope()),
		LabelSessionProfileUserID: profile.UserID(),
	}
	annotations := make(map[string]string)
	if profile.TeamID() != "" {
		labels[LabelSessionProfileTeamIDHash] = services.HashTeamID(profile.TeamID())
		annotations[AnnotationSessionProfileTeamID] = profile.TeamID()
	}

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName,
			Namespace:   r.namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeySessionProfile: data,
		},
	}, nil
}

func (r *KubernetesSessionProfileRepository) jsonToEntity(pj *sessionProfileJSON) *entities.SessionProfile {
	profile := entities.NewSessionProfile(pj.ID, pj.Name, pj.UserID)
	profile.SetVersion(normalizeSessionProfileVersion(pj.Version))
	profile.SetDescription(pj.Description)
	profile.SetScope(pj.Scope)
	profile.SetTeamID(pj.TeamID)
	profile.SetIsDefault(pj.IsDefault)
	profile.SetSelectorTags(pj.SelectorTags)
	profile.SetSelectorRepositories(pj.SelectorRepositories)
	profile.SetCreatedAt(pj.CreatedAt)
	profile.SetUpdatedAt(pj.UpdatedAt)

	cfg := entities.NewSessionProfileConfig()
	cfg.SecretBindings = pj.Config.SecretBindings
	cfg.SetEnvironment(pj.Config.Environment)
	cfg.SetTags(pj.Config.Tags)
	cfg.SetPool(pj.Config.Pool)
	cfg.SetSettingsTeamID(pj.Config.SettingsTeamID)
	cfg.SetInitialMessageTemplate(pj.Config.InitialMessageTemplate)
	cfg.SetReuseMessageTemplate(pj.Config.ReuseMessageTemplate)
	cfg.SetCommandWrapperTemplate(pj.Config.CommandWrapperTemplate)
	cfg.SetSystemPrompt(pj.Config.SystemPrompt)
	cfg.SetSystemPromptMode(pj.Config.SystemPromptMode)
	cfg.SetParams(pj.Config.Params)
	cfg.SetReuseSession(pj.Config.ReuseSession)
	cfg.SetSandboxPolicyID(pj.Config.SandboxPolicyID)
	cfg.SetSessionTTL(pj.Config.SessionTTL)
	cfg.SetUnsyncedFilePaths(pj.Config.UnsyncedFilePaths)
	cfg.SetSourceSessionProfileID(pj.Config.SourceSessionProfileID)
	cfg.SetSecretIDs(pj.Config.SecretIDs)
	cfg.SecretKeys = pj.Config.SecretKeys
	cfg.SetCompatibleAPISecretID(pj.Config.CompatibleAPISecretID)
	cfg.SetCompatibleAPISecretIDs(pj.Config.CompatibleAPISecretIDs)
	cfg.SetSlackPosting(pj.Config.SlackPosting)
	cfg.SetGitHubRepositories(pj.Config.GitHubRepositories)
	cfg.SetSkills(pj.Config.Skills)
	cfg.SetPiPackages(pj.Config.PiPackages)
	cfg.SetSessionState(pj.Config.SessionState)
	cfg.SetPolicyYAML(pj.Config.PolicyYAML)
	if pj.Config.ACPCapabilities != nil {
		cfg.SetACPCapabilities(*pj.Config.ACPCapabilities)
	}
	cfg.SetAuthorizedTeamIDs(pj.Config.AuthorizedTeamIDs)
	cfg.SetAPITokenRoles(pj.Config.APITokenRoles)
	cfg.SetProfileFiles(pj.Config.Files)
	cfg.SetProfileRepositories(pj.Config.Repositories)
	if pj.Config.MCPServers != nil {
		servers := entities.NewMCPServersSettings()
		for name, item := range pj.Config.MCPServers {
			if item == nil {
				continue
			}
			server := entities.NewMCPServer(name, item.Type)
			server.SetURL(item.URL)
			server.SetCommand(item.Command)
			server.SetArgs(item.Args)
			server.SetEnv(item.Env)
			server.SetHeaders(item.Headers)
			servers.SetServer(name, server)
		}
		cfg.SetMCPServers(servers)
	}
	profile.SetConfig(cfg)

	return profile
}

func (r *KubernetesSessionProfileRepository) entityToJSON(profile *entities.SessionProfile) *sessionProfileJSON {
	cfg := profile.Config()
	mcpServers := make(map[string]*mcpServerJSON)
	if cfg.MCPServers() != nil {
		for name, server := range cfg.MCPServers().Servers() {
			mcpServers[name] = &mcpServerJSON{Type: server.Type(), URL: server.URL(), Command: server.Command(), Args: server.Args(), Env: server.Env(), Headers: server.Headers()}
		}
	}
	return &sessionProfileJSON{
		ID:                   profile.ID(),
		Version:              profile.Version(),
		Name:                 profile.Name(),
		Description:          profile.Description(),
		UserID:               profile.UserID(),
		Scope:                profile.Scope(),
		TeamID:               profile.TeamID(),
		IsDefault:            profile.IsDefault(),
		SelectorTags:         profile.SelectorTags(),
		SelectorRepositories: profile.SelectorRepositories(),
		Config: sessionProfileConfigJSON{
			Environment:            cfg.Environment(),
			Tags:                   cfg.Tags(),
			Pool:                   cfg.Pool(),
			SettingsTeamID:         cfg.SettingsTeamID(),
			InitialMessageTemplate: cfg.InitialMessageTemplate(),
			ReuseMessageTemplate:   cfg.ReuseMessageTemplate(),
			CommandWrapperTemplate: cfg.CommandWrapperTemplate(),
			SystemPrompt:           cfg.SystemPrompt(),
			SystemPromptMode:       cfg.SystemPromptMode(),
			Params:                 cfg.Params(),
			ReuseSession:           cfg.ReuseSession(),
			SandboxPolicyID:        cfg.SandboxPolicyID(),
			SessionTTL:             cfg.SessionTTL(),
			UnsyncedFilePaths:      cfg.UnsyncedFilePaths(),
			SourceSessionProfileID: cfg.SourceSessionProfileID(),
			SecretIDs:              cfg.SecretIDs(),
			SecretKeys:             cfg.SecretKeys,
			CompatibleAPISecretID:  cfg.CompatibleAPISecretID(),
			CompatibleAPISecretIDs: cfg.CompatibleAPISecretIDs(),
			SlackPosting:           cfg.SlackPosting(),
			GitHubRepositories:     cfg.GitHubRepositories(),
			Skills:                 cfg.Skills(),
			PiPackages:             cfg.PiPackages(),
			Files:                  cfg.ProfileFiles(),
			Repositories:           cfg.ProfileRepositories(),
			MCPServers:             mcpServers,
			SessionState:           cfg.SessionState(),
			PolicyYAML:             cfg.PolicyYAML(),
			ACPCapabilities:        cfg.ACPCapabilitiesOrNil(),
			AuthorizedTeamIDs:      cfg.AuthorizedTeamIDs(),
			APITokenRoles:          cfg.APITokenRoles(),
		},
		CreatedAt: profile.CreatedAt(),
		UpdatedAt: profile.UpdatedAt(),
	}
}

func (r *KubernetesSessionProfileRepository) decodeProfile(ctx context.Context, pj *sessionProfileJSON) (*entities.SessionProfile, error) {
	codex, err := r.connections.decodeConnection(ctx, pj.Config.CodexConnection)
	if err != nil {
		return nil, err
	}
	claude, err := r.connections.decodeConnection(ctx, pj.Config.ClaudeConnection)
	if err != nil {
		return nil, err
	}
	pi, err := r.connections.decodeConnection(ctx, pj.Config.PiConnection)
	if err != nil {
		return nil, err
	}
	p := r.jsonToEntity(pj)
	cfg := p.Config()
	cfg.SetCodexConnection(codex)
	cfg.SetClaudeConnection(claude)
	cfg.SetPiConnection(pi)
	if len(cfg.SecretBindings) > 0 {
		owner := entities.SlackPostingSettingsOwner(p, cfg)
		settings, err := r.connections.FindByName(settingsaccess.Profile(ctx, owner), owner)
		if err != nil {
			return nil, err
		}
		if err := cfg.ResolveProfileBindings(settings); err != nil {
			return nil, err
		}
	}

	p.SetConfig(cfg)
	p.SetUpdatedAt(pj.UpdatedAt)
	return p, nil
}
