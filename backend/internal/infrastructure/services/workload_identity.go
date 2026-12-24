package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

type workloadIdentityProfile struct {
	core.WorkloadIdentityPolicy
	ServiceAccountName string               `json:"serviceAccountName"`
	Stock              int                  `json:"stock"`
	Env                []corev1.EnvVar      `json:"env"`
	VolumeMounts       []corev1.VolumeMount `json:"volumeMounts"`
	Volumes            []corev1.Volume      `json:"volumes"`
}

func loadWorkloadIdentityProfiles() (map[string]workloadIdentityProfile, error) {
	raw := os.Getenv("AGENTAPI_K8S_WORKLOAD_IDENTITY_PROFILES")
	if raw == "" {
		return nil, nil
	}
	var profiles map[string]workloadIdentityProfile
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profiles); err != nil {
		return nil, fmt.Errorf("decode workload identity profiles: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("invalid trailing workload identity configuration")
	}
	accounts := make(map[string]bool)
	for name, profile := range profiles {
		account := profile.ServiceAccountName
		if len(validation.IsDNS1123Label(name)) != 0 || len(validation.IsDNS1123Subdomain(account)) != 0 ||
			account == "default" || accounts[account] || profile.Stock < 0 ||
			len(profile.Env) == 0 || len(profile.VolumeMounts) == 0 || len(profile.Volumes) == 0 ||
			len(profile.AllowedUsers)+len(profile.AllowedTeams) == 0 {
			return nil, fmt.Errorf("invalid workload identity profile %q", name)
		}
		accounts[account] = true
	}
	return profiles, nil
}

func (m *KubernetesSessionManager) AuthorizeWorkloadIdentity(subject core.WorkloadIdentitySubject) (string, error) {
	profiles, err := loadWorkloadIdentityProfiles()
	if err != nil {
		return "", err
	}
	profile, defined := profiles[subject.Profile]
	if !defined || !profile.Allows(subject) {
		return "", core.ErrUnauthorized
	}
	return profile.revision()
}

func applyWorkloadIdentity(template *corev1.PodTemplateSpec, profile workloadIdentityProfile) error {
	spec := &template.Spec
	for i := range spec.Containers {
		container := &spec.Containers[i]
		if container.Name != "agentapi" {
			continue
		}
		for _, env := range profile.Env {
			for _, existing := range container.Env {
				if existing.Name == env.Name {
					return fmt.Errorf("workload identity environment variable %q is already defined", env.Name)
				}
			}
		}
		spec.ServiceAccountName = profile.ServiceAccountName
		automount := false
		spec.AutomountServiceAccountToken = &automount
		container.Env = append(container.Env, profile.Env...)
		container.VolumeMounts = append(container.VolumeMounts, profile.VolumeMounts...)
		spec.Volumes = append(spec.Volumes, profile.Volumes...)
		return nil
	}
	return fmt.Errorf("workload identity requires the agentapi container")
}

func (profile workloadIdentityProfile) revision() (string, error) {
	// Inventory size is operational configuration and does not grant authority.
	profile.Stock = 0
	return core.WorkloadIdentityRevision(profile)
}

const (
	workloadIdentityRevisionLabel = "agentapi.proxy/wif-revision"
	workloadIdentityProfileLabel  = "agentapi.proxy/wif-profile"
)

// ReconcileWorkloadIdentityStock shares the pool capacity limit with ordinary
// runners. Only the installation pool maintains an idle floor.
func (m *KubernetesSessionManager) ReconcileWorkloadIdentityStock(ctx context.Context, pool *core.PoolSupplier, total int) (int, error) {
	m.mutex.RLock()
	installationPool := m.runnerDefaultPool
	m.mutex.RUnlock()
	profiles, err := loadWorkloadIdentityProfiles()
	if err != nil {
		return total, err
	}
	names := slices.Sorted(maps.Keys(profiles))
	revisions := make(map[string]string, len(profiles))
	for _, name := range names {
		revision, err := profiles[name].revision()
		if err != nil {
			return total, err
		}
		revisions[name] = revision
	}
	selector := m.managerScopedSelector("agentapi.proxy/stock in (creating,true),agentapi.proxy/session-pool=" + pool.Pool + "," + workloadIdentityRevisionLabel)
	services, err := m.client.CoreV1().Services(m.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return total, err
	}
	for _, service := range services.Items {
		if revisions[service.Labels[workloadIdentityProfileLabel]] == service.Labels[workloadIdentityRevisionLabel] {
			continue
		}
		id := service.Labels["agentapi.proxy/session-id"]
		if id == "" {
			continue
		}
		retired, err := m.retireStockRunner(ctx, id)
		if err != nil {
			return total, err
		}
		if retired {
			if err := m.deleteSessionResourcesByID(ctx, id); err != nil {
				return total, err
			}
		}
	}
	for _, name := range names {
		revision := revisions[name]
		for _, dind := range []bool{false, true} {
			desired := pool.PendingIdentityRunners[revision][strconv.FormatBool(dind)]
			if !dind && pool.Pool == installationPool {
				desired = max(desired, profiles[name].Stock)
			}
			if desired == 0 {
				continue
			}
			idle, err := m.countStockSessionsForPool(ctx, pool.Pool, dind, revision)
			if err != nil {
				return total, err
			}
			for idle < desired && (pool.MaxRunners <= 0 || total < pool.MaxRunners) {
				identity := &core.WorkloadIdentityRunner{Profile: name, Revision: revision}
				if err := m.createStockSessionForPool(ctx, pool.Pool, dind, identity); err != nil {
					return total, err
				}
				idle++
				total++
			}
		}
	}
	return total, nil
}
