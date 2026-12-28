package services

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const dinkImage = "ghcr.io/takutakahashi/dink:sha-fafe03f9673658d189ec7e68330fc37d2aa05045"

// dink v0.1.0 terminates each component of the scope digest with a NUL.
func dinkHash(scope string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(scope+"\x00")))[:24]
}

func dinkSlot(hash, kind string, index int) string {
	return fmt.Sprintf("dink-%s-%s-%d", hash, kind, index)
}

// Keep these rules in sync with dink --print-slot-role. Top-level creates
// are limited by the admission policy using the caller's named GET grants.
func dinkRole(namespace, hash string, count int) *rbac.Role {
	root := "dink-instance-" + hash

	role := &rbac.Role{TypeMeta: meta.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role"}, ObjectMeta: meta.ObjectMeta{Name: root, Namespace: namespace}}
	names := func(kinds ...string) []string {
		var result []string
		for _, kind := range kinds {
			for i := 0; i < count; i++ {
				result = append(result, dinkSlot(hash, kind, i))
			}
		}
		return result
	}
	add := func(group string, resources, objects []string, verbs ...string) {
		role.Rules = append(role.Rules, rbac.PolicyRule{APIGroups: []string{group}, Resources: resources, ResourceNames: objects, Verbs: verbs})
	}
	add("", []string{"configmaps", "pods", "services", "persistentvolumeclaims"}, nil, "create")
	add("apps", []string{"deployments"}, nil, "create")
	add("networking.k8s.io", []string{"networkpolicies"}, nil, "create")
	add("", []string{"configmaps"}, []string{root}, "get")
	add("", []string{"configmaps"}, names("container", "image", "exec", "volume", "network", "dns"), "get", "update", "delete")
	pods := names("container")
	add("", []string{"pods"}, pods, "get", "delete")
	add("", []string{"pods/log"}, pods, "get")
	add("", []string{"pods/exec", "pods/attach", "pods/portforward"}, pods, "create")
	add("", []string{"persistentvolumeclaims"}, names("volume"), "get", "delete")
	add("", []string{"services"}, names("dns"), "get", "update", "delete")
	add("apps", []string{"deployments"}, names("dns"), "get", "update", "delete")
	add("networking.k8s.io", []string{"networkpolicies"}, append(names("network", "dns"), dinkSlot(hash, "bridge", 0)), "get", "update", "delete")
	return role
}

func (m *KubernetesSessionManager) configureDink(scope string, dep *apps.Deployment) error {
	cfg := m.k8sConfig
	if cfg.DinkSlots < 1 || cfg.DinkSlots > 256 {
		return fmt.Errorf("invalid dink slot count %d", cfg.DinkSlots)
	}
	spec := &dep.Spec.Template.Spec
	agent := findContainerByName(spec.Containers, "agentapi")
	if agent == nil || findContainerByName(spec.Containers, "docker-dind") != nil {
		return fmt.Errorf("invalid containers for dink")
	}
	if spec.ShareProcessNamespace != nil && *spec.ShareProcessNamespace {
		return fmt.Errorf("dink requires separate process namespaces")
	}
	const socketDir = "/run/dink"
	const endpoint = "unix://" + socketDir + "/docker.sock"
	socket := core.VolumeMount{Name: "dink-socket", MountPath: socketDir}
	mountSocket := func(client *core.Container) {
		client.VolumeMounts = append(client.VolumeMounts, socket)
		client.Env = slices.DeleteFunc(client.Env, func(v core.EnvVar) bool { return v.Name == "DOCKER_HOST" })
		client.Env = append(client.Env, core.EnvVar{Name: "DOCKER_HOST", Value: endpoint})
	}
	mountSocket(agent)
	if executor := findContainerByName(spec.InitContainers, "executor"); executor != nil {
		mountSocket(executor)
	}
	spec.ServiceAccountName = "dink-instance-" + dinkHash(scope)
	spec.AutomountServiceAccountToken = boolPtr(false)
	spec.Volumes = append(spec.Volumes, core.Volume{Name: socket.Name, VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}},
		core.Volume{Name: "dink-api", VolumeSource: core.VolumeSource{Projected: &core.ProjectedVolumeSource{Sources: []core.VolumeProjection{
			{ServiceAccountToken: &core.ServiceAccountTokenProjection{ExpirationSeconds: int64Ptr(3600), Path: "token"}},
			{ConfigMap: &core.ConfigMapProjection{LocalObjectReference: core.LocalObjectReference{Name: "kube-root-ca.crt"}, Items: []core.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
		}}}})
	image := cfg.DinDImage
	if image == "" || image == "docker:dind" {
		image = dinkImage
	}
	spec.Containers = append(spec.Containers, core.Container{
		Name:            "docker-dind",
		Image:           image,
		ImagePullPolicy: core.PullPolicy(cfg.ImagePullPolicy),
		Args:            []string{"--namespace", m.namespace, "--scope", scope, "--reserved-slots", strconv.Itoa(cfg.DinkSlots), "--listen", endpoint},
		SecurityContext: &core.SecurityContext{AllowPrivilegeEscalation: boolPtr(false), RunAsNonRoot: boolPtr(true), Capabilities: &core.Capabilities{Drop: []core.Capability{"ALL"}}, SeccompProfile: &core.SeccompProfile{Type: core.SeccompProfileTypeRuntimeDefault}},
		Resources:       buildResourceRequirements(cfg.DinDCPURequest, cfg.DinDCPULimit, cfg.DinDMemoryRequest, cfg.DinDMemoryLimit),
		VolumeMounts:    []core.VolumeMount{socket, {Name: "dink-api", MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true}},
	})
	dep.Spec.Strategy = apps.DeploymentStrategy{Type: apps.RecreateDeploymentStrategyType}
	return nil
}

func (m *KubernetesSessionManager) prepareDink(ctx context.Context, s *KubernetesSession, dep *apps.Deployment) error {
	if m.k8sConfig.DinDMode != config.KubernetesSessionDinDModeDink || findContainerByName(dep.Spec.Template.Spec.Containers, "docker-dind") == nil {
		return nil
	}
	hash := dinkHash(s.id)
	slots := m.k8sConfig.DinkSlots
	role := dinkRole(m.namespace, hash, slots)
	if dep.Spec.Template.Spec.ServiceAccountName != role.Name || len(dep.OwnerReferences) != 1 || dep.OwnerReferences[0].UID == "" {
		return fmt.Errorf("missing dink session owner or account")
	}
	metadata := meta.ObjectMeta{Name: role.Name, Namespace: m.namespace, OwnerReferences: dep.OwnerReferences}
	role.ObjectMeta = metadata
	account := &core.ServiceAccount{ObjectMeta: metadata, AutomountServiceAccountToken: boolPtr(false)}
	root := &core.ConfigMap{ObjectMeta: metadata}
	root.Labels = map[string]string{"dink.io/managed": "true", "dink.io/kind": "instance", "dink.io/scope-hash": hash[:16]}
	root.Annotations = map[string]string{"dink.io/scope": s.id, "dink.io/reserved-slots": strconv.Itoa(slots)}
	binding := &rbac.RoleBinding{ObjectMeta: metadata, RoleRef: rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "Role", Name: role.Name}, Subjects: []rbac.Subject{{Kind: "ServiceAccount", Namespace: m.namespace, Name: role.Name}}}
	client := m.client
	if err := createDinkResource(ctx, client.CoreV1().ConfigMaps(m.namespace), root, func(v *core.ConfigMap) bool {
		return v.Annotations["dink.io/scope"] == s.id && v.Annotations["dink.io/reserved-slots"] == strconv.Itoa(slots)
	}); err != nil {
		return err
	}
	if err := createDinkResource(ctx, client.CoreV1().ServiceAccounts(m.namespace), account, func(v *core.ServiceAccount) bool {
		return v.AutomountServiceAccountToken != nil && !*v.AutomountServiceAccountToken
	}); err != nil {
		return err
	}
	if err := createDinkResource(ctx, client.RbacV1().Roles(m.namespace), role, func(v *rbac.Role) bool { return reflect.DeepEqual(v.Rules, role.Rules) }); err != nil {
		return err
	}
	return createDinkResource(ctx, client.RbacV1().RoleBindings(m.namespace), binding, func(v *rbac.RoleBinding) bool {
		return v.RoleRef == binding.RoleRef && slices.Equal(v.Subjects, binding.Subjects)
	})
}

type dinkResourceClient[T meta.Object] interface {
	Create(context.Context, T, meta.CreateOptions) (T, error)
	Get(context.Context, string, meta.GetOptions) (T, error)
}

// Retry partial provisioning only for the same Service UID and exact grants.
func createDinkResource[T meta.Object](ctx context.Context, client dinkResourceClient[T], obj T, valid func(T) bool) error {
	_, err := client.Create(ctx, obj, meta.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	current, err := client.Get(ctx, obj.GetName(), meta.GetOptions{})
	if err != nil {
		return err
	}
	if current.GetDeletionTimestamp() != nil || !reflect.DeepEqual(current.GetOwnerReferences(), obj.GetOwnerReferences()) || !valid(current) {
		return fmt.Errorf("conflicting dink resource %T %s", obj, obj.GetName())
	}
	return nil
}
