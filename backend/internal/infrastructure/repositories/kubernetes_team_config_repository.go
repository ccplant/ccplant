package repositories

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

const (
	// LabelTeamConfig is the label key for team config resources
	LabelTeamConfig = "agentapi.proxy/team-config"
	// LabelTeamID is the label key for team ID
	LabelTeamID                   = "agentapi.proxy/team-id"
	LabelTeamConfigOwnerPrefix    = "agentapi.proxy/team-owner-"
	LabelTeamConfigExternalPrefix = "agentapi.proxy/team-external-"
	// SecretKeyConfig is the key in the Secret data for team config JSON
	SecretKeyConfig = "config"
	// TeamConfigSecretPrefix is the prefix for team config Secret names
	TeamConfigSecretPrefix = "agentapi-team-config-"
)

// teamConfigJSON is the JSON representation of team config stored in Secret
type teamConfigJSON struct {
	TeamID         string                         `json:"team_id"`
	PrincipalID    string                         `json:"principal_id,omitempty"`
	Name           string                         `json:"name,omitempty"`
	OwnerIDs       []string                       `json:"owner_ids,omitempty"`
	ExternalTeams  []entities.ExternalTeamBinding `json:"external_teams,omitempty"`
	ServiceAccount *serviceAccountJSON            `json:"service_account,omitempty"`
	EnvVars        map[string]string              `json:"env_vars,omitempty"`
}

// serviceAccountJSON is the JSON representation of service account
type serviceAccountJSON struct {
	UserID      string   `json:"user_id"`
	APIKey      string   `json:"api_key"`
	Permissions []string `json:"permissions"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

// KubernetesTeamConfigRepository implements TeamConfigRepository using Kubernetes Secrets
type KubernetesTeamConfigRepository struct {
	client    kubernetes.Interface
	namespace string
}

// NewKubernetesTeamConfigRepository creates a new KubernetesTeamConfigRepository
func NewKubernetesTeamConfigRepository(client kubernetes.Interface, namespace string) *KubernetesTeamConfigRepository {
	return &KubernetesTeamConfigRepository{
		client:    client,
		namespace: namespace,
	}
}

// Save persists team configuration (creates or updates)
func (r *KubernetesTeamConfigRepository) Save(ctx context.Context, config *entities.TeamConfig) error {
	if config.PrincipalID() == "" {
		principalID, err := entities.NewTeamPrincipalID()
		if err != nil {
			return err
		}
		config.SetPrincipalID(principalID)
	}
	if err := config.Validate(); err != nil {
		return fmt.Errorf("invalid team config: %w", err)
	}

	secretName := r.secretName(config.TeamID())
	labelValue := sanitizeTeamIDForLabel(config.TeamID())

	// Convert to JSON
	data, err := r.toJSON(config)
	if err != nil {
		return fmt.Errorf("failed to marshal team config: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: r.namespace,
			Labels:    teamConfigLabels(config, labelValue),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeyConfig: data,
		},
	}

	// Check if secret exists
	existing, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			if config.Revision() != "" {
				return errors.NewConflict(corev1.Resource("secrets"), secretName, fmt.Errorf("team deleted"))
			}
			// Create new secret
			created, err := r.client.CoreV1().Secrets(r.namespace).Create(ctx, secret, metav1.CreateOptions{})
			if err != nil {
				return fmt.Errorf("failed to create team config secret: %w", err)
			}
			config.SetRevision(created.ResourceVersion)
			return nil
		}
		return fmt.Errorf("failed to get team config secret: %w", err)
	}

	// Discovery, label backfills and service-account writes must not
	// overwrite a more recent owner or mapping change.
	if existing.ResourceVersion != config.Revision() {
		return errors.NewConflict(corev1.Resource("secrets"), secretName, fmt.Errorf("team changed"))
	}
	// Update existing secret
	existing.Data = secret.Data
	existing.Labels = secret.Labels
	updated, err := r.client.CoreV1().Secrets(r.namespace).Update(ctx, existing, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update team config secret: %w", err)
	}

	config.SetRevision(updated.ResourceVersion)
	return nil
}

// FindByTeamID retrieves a team configuration by team ID
func (r *KubernetesTeamConfigRepository) FindByTeamID(ctx context.Context, teamID string) (*entities.TeamConfig, error) {
	secretName := r.secretName(teamID)

	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("team config not found for team %s", teamID)
		}
		return nil, fmt.Errorf("failed to get team config secret: %w", err)
	}

	config, err := r.fromSecret(secret)
	if err != nil {
		return nil, fmt.Errorf("failed to parse team config: %w", err)
	}

	if config.PrincipalID() != "" {
		return config, nil
	}

	// Adopt legacy TeamConfigs in place. resourceVersion makes this an atomic
	// compare-and-swap: on a concurrent migration, reload the winner's ULID.
	principalID, err := entities.NewTeamPrincipalID()
	if err != nil {
		return nil, err
	}
	config.SetPrincipalID(principalID)
	data, err := r.toJSON(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal adopted team config: %w", err)
	}
	secret.Data[SecretKeyConfig] = data
	if secret, err = r.client.CoreV1().Secrets(r.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		if errors.IsConflict(err) {
			return r.FindByTeamID(ctx, teamID)
		}
		return nil, fmt.Errorf("failed to adopt legacy team config: %w", err)
	}
	config.SetRevision(secret.ResourceVersion)
	return config, nil
}

// Delete removes a team configuration
func (r *KubernetesTeamConfigRepository) Delete(ctx context.Context, teamID string) error {
	secretName := r.secretName(teamID)

	err := r.client.CoreV1().Secrets(r.namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return fmt.Errorf("team config not found for team %s", teamID)
		}
		return fmt.Errorf("failed to delete team config secret: %w", err)
	}

	return nil
}

// Exists checks if a team configuration exists
func (r *KubernetesTeamConfigRepository) Exists(ctx context.Context, teamID string) (bool, error) {
	secretName := r.secretName(teamID)

	_, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check team config existence: %w", err)
	}

	return true, nil
}

// List retrieves all team configurations
func (r *KubernetesTeamConfigRepository) List(ctx context.Context) ([]*entities.TeamConfig, error) {
	// List secrets with team config label
	listOptions := metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=true", LabelTeamConfig),
	}

	secretList, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, listOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to list team config secrets: %w", err)
	}

	configs := make([]*entities.TeamConfig, 0, len(secretList.Items))
	for i := range secretList.Items {
		var stored teamConfigJSON
		if err := json.Unmarshal(secretList.Items[i].Data[SecretKeyConfig], &stored); err != nil {
			fmt.Printf("Warning: failed to parse team config from secret %s: %v\n", secretList.Items[i].Name, err)
			continue
		}
		config, err := r.FindByTeamID(ctx, stored.TeamID)
		if err != nil {
			// Log error but continue with other configs
			fmt.Printf("Warning: failed to parse team config from secret %s: %v\n", secretList.Items[i].Name, err)
			continue
		}
		configs = append(configs, config)
		if !containsTeamConfigLookupLabels(secretList.Items[i].Labels, config) {
			if err := r.Save(ctx, config); err != nil {
				return nil, fmt.Errorf("backfill team config lookup labels for %s: %w", config.TeamID(), err)
			}
		}
	}

	return configs, nil
}

// ListRelevant resolves authentication-time team mappings with indexed label
// queries. It never lists every TeamConfig. List() backfills these labels for
// records written before the indexes were introduced.
func (r *KubernetesTeamConfigRepository) ListRelevant(ctx context.Context, memberships []entities.GitHubTeamMembership, principalID string) ([]*entities.TeamConfig, error) {
	selectors := make(map[string]struct{})
	if principalID = strings.TrimSpace(principalID); principalID != "" {
		selectors[teamConfigOwnerLabel(principalID)+"=true"] = struct{}{}
	}
	for _, membership := range memberships {
		organization := strings.ToLower(strings.TrimSpace(membership.Organization))
		teamSlug := strings.ToLower(strings.TrimSpace(membership.TeamSlug))
		if organization == "" || teamSlug == "" {
			continue
		}
		selectors[teamConfigExternalLabel(organization, teamSlug)+"=true"] = struct{}{}
	}

	configs := make(map[string]*entities.TeamConfig)
	for selector := range selectors {
		secrets, err := r.client.CoreV1().Secrets(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: LabelTeamConfig + "=true," + selector})
		if err != nil {
			return nil, fmt.Errorf("list relevant team configs: %w", err)
		}
		for i := range secrets.Items {
			config, err := r.fromSecret(&secrets.Items[i])
			if err != nil {
				return nil, fmt.Errorf("parse relevant team config %s: %w", secrets.Items[i].Name, err)
			}
			configs[config.TeamID()] = config
		}
	}

	// Direct/discovered teams use organization/slug as the TeamID. Point GETs
	// preserve compatibility while startup List() backfills older indexes.
	for _, membership := range memberships {
		teamID := strings.ToLower(strings.TrimSpace(membership.Organization)) + "/" + strings.ToLower(strings.TrimSpace(membership.TeamSlug))
		if teamID == "/" {
			continue
		}
		if config, err := r.FindByTeamID(ctx, teamID); err == nil {
			configs[config.TeamID()] = config
		}
	}

	result := make([]*entities.TeamConfig, 0, len(configs))
	for _, config := range configs {
		result = append(result, config)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].TeamID() < result[j].TeamID() })
	return result, nil
}

func teamConfigLabels(config *entities.TeamConfig, teamIDLabel string) map[string]string {
	labels := map[string]string{LabelTeamConfig: "true", LabelTeamID: teamIDLabel}
	for _, ownerID := range config.OwnerIDs() {
		if ownerID = strings.TrimSpace(ownerID); ownerID != "" {
			labels[teamConfigOwnerLabel(ownerID)] = "true"
		}
	}
	for _, binding := range config.ExternalTeams() {
		organization := strings.ToLower(strings.TrimSpace(binding.Organization))
		teamSlug := strings.ToLower(strings.TrimSpace(binding.TeamSlug))
		if organization != "" && teamSlug != "" {
			labels[teamConfigExternalLabel(organization, teamSlug)] = "true"
		}
	}
	return labels
}

func containsTeamConfigLookupLabels(labels map[string]string, config *entities.TeamConfig) bool {
	expected := teamConfigLabels(config, sanitizeTeamIDForLabel(config.TeamID()))
	for key, value := range expected {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func teamConfigOwnerLabel(principalID string) string {
	return LabelTeamConfigOwnerPrefix + services.HashLabelValue(principalID)
}

func teamConfigExternalLabel(organization, teamSlug string) string {
	return LabelTeamConfigExternalPrefix + services.HashLabelValue(organization+"/"+teamSlug)
}

// secretName generates the secret name from team ID
func (r *KubernetesTeamConfigRepository) secretName(teamID string) string {
	// Sanitize team ID for Kubernetes resource name
	sanitized := strings.ToLower(teamID)
	sanitized = strings.ReplaceAll(sanitized, "/", "-")
	// Replace any characters that are not alphanumeric or hyphen
	reg := regexp.MustCompile(`[^a-z0-9-]`)
	sanitized = reg.ReplaceAllString(sanitized, "-")
	return TeamConfigSecretPrefix + sanitized
}

// toJSON converts team config to JSON bytes
func (r *KubernetesTeamConfigRepository) toJSON(config *entities.TeamConfig) ([]byte, error) {
	jsonData := &teamConfigJSON{
		TeamID:        config.TeamID(),
		PrincipalID:   config.PrincipalID(),
		Name:          config.Name(),
		OwnerIDs:      config.OwnerIDs(),
		ExternalTeams: config.ExternalTeams(),
		EnvVars:       config.EnvVars(),
	}

	// Convert service account if present
	if sa := config.ServiceAccount(); sa != nil {
		permissions := make([]string, len(sa.Permissions()))
		for i, p := range sa.Permissions() {
			permissions[i] = string(p)
		}

		jsonData.ServiceAccount = &serviceAccountJSON{
			UserID:      string(sa.UserID()),
			APIKey:      sa.APIKey(),
			Permissions: permissions,
			CreatedAt:   sa.CreatedAt().Format(time.RFC3339),
			UpdatedAt:   sa.UpdatedAt().Format(time.RFC3339),
		}
	}

	return json.Marshal(jsonData)
}

// fromSecret converts Kubernetes Secret to TeamConfig entity
func (r *KubernetesTeamConfigRepository) fromSecret(secret *corev1.Secret) (*entities.TeamConfig, error) {
	data, ok := secret.Data[SecretKeyConfig]
	if !ok {
		return nil, fmt.Errorf("secret %s does not contain %s key", secret.Name, SecretKeyConfig)
	}

	var jsonData teamConfigJSON
	if err := json.Unmarshal(data, &jsonData); err != nil {
		return nil, fmt.Errorf("failed to unmarshal team config: %w", err)
	}

	// Convert service account if present
	var serviceAccount *entities.ServiceAccount
	if jsonData.ServiceAccount != nil {
		sa := jsonData.ServiceAccount

		// Parse timestamps
		createdAt, err := time.Parse(time.RFC3339, sa.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to parse created_at: %w", err)
		}

		updatedAt, err := time.Parse(time.RFC3339, sa.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to parse updated_at: %w", err)
		}

		// Convert permissions
		permissions := make([]entities.Permission, len(sa.Permissions))
		for i, p := range sa.Permissions {
			permissions[i] = entities.Permission(p)
		}

		serviceAccount = entities.NewServiceAccount(
			jsonData.TeamID,
			entities.UserID(sa.UserID),
			sa.APIKey,
			permissions,
		)
		// Set the actual timestamps from storage
		serviceAccount.SetCreatedAt(createdAt)
		serviceAccount.SetUpdatedAt(updatedAt)
	}

	config := entities.NewTeamConfig(jsonData.TeamID, serviceAccount, jsonData.EnvVars)
	config.SetRevision(secret.ResourceVersion)
	config.SetPrincipalID(jsonData.PrincipalID)
	config.SetName(jsonData.Name)
	config.SetOwnerIDs(jsonData.OwnerIDs)
	config.SetExternalTeams(jsonData.ExternalTeams)
	return config, nil
}

// sanitizeTeamIDForLabel converts team ID to a valid Kubernetes label value
func sanitizeTeamIDForLabel(teamID string) string {
	// Kubernetes label values must be 63 characters or less
	// and match regex: (([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])?
	sanitized := strings.ToLower(teamID)
	sanitized = strings.ReplaceAll(sanitized, "/", "-")
	// Replace any invalid characters
	reg := regexp.MustCompile(`[^a-z0-9-_.]`)
	sanitized = reg.ReplaceAllString(sanitized, "-")

	// Ensure it starts and ends with alphanumeric
	sanitized = strings.Trim(sanitized, "-_.")

	// Truncate to 63 characters
	if len(sanitized) > 63 {
		sanitized = sanitized[:63]
		sanitized = strings.TrimRight(sanitized, "-_.")
	}

	return sanitized
}

// CommitTeam applies only the granted field change to the current record.
// Never upsert a stale update, including after deletion and recreation.
func (r *KubernetesTeamConfigRepository) CommitTeam(ctx context.Context, m auth.TeamMutation, t *entities.TeamConfig) error {
	op := m.Operation()
	if !m.Allows(ctx, op, t) {
		return fmt.Errorf("invalid team mutation")
	}
	secrets := r.client.CoreV1().Secrets(r.namespace)
	name := r.secretName(t.TeamID())
	var secret *corev1.Secret
	if op == entities.PermissionTeamCreate {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace}, Type: corev1.SecretTypeOpaque}
		fresh := entities.NewTeamConfig(t.TeamID(), nil, nil)
		fresh.SetName(t.Name())
		fresh.SetOwnerIDs(t.OwnerIDs())
		fresh.SetPrincipalID(t.PrincipalID())
		t = fresh
	} else {
		var err error
		secret, err = secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		current, err := r.fromSecret(secret)
		if err != nil {
			return err
		}
		if secret.ResourceVersion == "" || !m.Allows(ctx, op, current) {
			return errors.NewConflict(corev1.Resource("secrets"), name, fmt.Errorf("team changed"))
		}
		switch op {
		case entities.PermissionTeamDelete:
			return secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &secret.ResourceVersion}})
		case entities.PermissionTeamRename:
			current.SetName(t.Name())
		case entities.PermissionTeamBind:
			bindings := []entities.ExternalTeamBinding{}
			for _, b := range current.ExternalTeams() {
				if b.ManagedBy == "discovery" {
					bindings = append(bindings, b)
				}
			}
			for _, b := range t.ExternalTeams() {
				if b.ManagedBy == "discovery" {
					continue
				}
				if b.ManagedBy != "api" || !m.CanBind(ctx, b) {
					return fmt.Errorf("unauthorized GitHub binding")
				}
				bindings = append(bindings, b)
			}
			slices.SortFunc(bindings, func(a, b entities.ExternalTeamBinding) int { return strings.Compare(a.GitHubTeam(), b.GitHubTeam()) })
			current.SetExternalTeams(bindings)
		default:
			return fmt.Errorf("invalid operation")
		}
		t = current
	}
	if err := t.Validate(); err != nil {
		return err
	}
	data, err := r.toJSON(t)
	if err != nil {
		return err
	}
	secret.Data = map[string][]byte{SecretKeyConfig: data}
	secret.Labels = teamConfigLabels(t, sanitizeTeamIDForLabel(t.TeamID()))
	if op == entities.PermissionTeamCreate {
		// Initialize settings before publishing the team.
		settingsRepo := NewKubernetesSettingsRepository(r.client, r.namespace)
		settings, err := settingsRepo.newSettingsSecret(ctx, entities.NewSettings(t.TeamID()), nil)
		if err != nil {
			return err
		}
		if _, err := secrets.Create(ctx, settings, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("failed to initialize team settings: %w", err)
		}
		_, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
		return err
	}
	_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	return err
}
