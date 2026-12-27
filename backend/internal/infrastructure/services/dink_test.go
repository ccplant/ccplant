package services

import (
	"slices"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDinkSessionGrants(t *testing.T) {
	ctx := t.Context()
	m := newWorkloadTestManager(t, false)
	m.k8sConfig.DinDMode = config.KubernetesSessionDinDModeDink
	m.k8sConfig.DinkSlots = 2
	s := newWorkloadTestSession()
	s.request.Docker = &entities.DockerParams{Enabled: true}
	_, err := m.client.CoreV1().Services(m.namespace).Create(ctx, &core.Service{ObjectMeta: meta.ObjectMeta{Name: s.ServiceName(), UID: "owner"}}, meta.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := m.buildDeployment(ctx, s, s.Request())
	if err != nil {
		t.Fatal(err)
	}
	spec := dep.Spec.Template.Spec
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Fatal("automatic token mount")
	}
	for _, container := range spec.Containers {
		hasToken := slices.ContainsFunc(container.VolumeMounts, func(v core.VolumeMount) bool { return v.Name == "dink-api" })
		if hasToken != (container.Name == "docker-dind") {
			t.Fatalf("unexpected token access in %s", container.Name)
		}
	}
	for range 2 {
		if err := m.prepareDink(ctx, s, dep); err != nil {
			t.Fatal(err)
		}
	}
	role, err := m.client.RbacV1().Roles(m.namespace).Get(ctx, spec.ServiceAccountName, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if role.OwnerReferences[0].UID != "owner" {
		t.Fatal("missing session owner")
	}
	for _, rule := range role.Rules {
		if slices.Contains(rule.Resources, "secrets") || slices.Contains(rule.Verbs, "list") {
			t.Fatal(rule)
		}
		if len(rule.ResourceNames) == 0 && !slices.Equal(rule.Verbs, []string{"create"}) {
			t.Fatal(rule)
		}
		if slices.Contains(rule.Resources, "pods/exec") && !slices.Equal(rule.ResourceNames, []string{dinkSlot(dinkHash(s.id), "container", 0), dinkSlot(dinkHash(s.id), "container", 1)}) {
			t.Fatal(rule)
		}
	}
	role.Rules = nil
	if _, err := m.client.RbacV1().Roles(m.namespace).Update(ctx, role, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.prepareDink(ctx, s, dep); err == nil {
		t.Fatal("accepted conflicting grants")
	}
}
