package services

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestBuildDeploymentMergesSessionPodTemplateFile(t *testing.T) {
	templateFile := filepath.Join(t.TempDir(), "session-pod-template.yaml")
	if err := os.WriteFile(templateFile, []byte(`
metadata:
  annotations:
    example.com/template: "enabled"
  labels:
    workload-type: agent-session
spec:
  serviceAccountName: overridden-service-account
  restartPolicy: Never
  priorityClassName: agent-session
  volumes:
    - name: extra-config
      configMap:
        name: extra-config
  containers:
    - name: agentapi
      command: ["bad-command"]
      args: ["bad-arg"]
      env:
        - name: EXTRA_ENV
          value: enabled
      resources:
        requests:
          cpu: "250m"
          memory: "256Mi"
        limits:
          cpu: "1500m"
          memory: "2Gi"
      volumeMounts:
        - name: extra-config
          mountPath: /etc/extra-config
          readOnly: true
    - name: observer
      image: busybox:1.36
      command: ["sleep", "3600"]
`), 0o600); err != nil {
		t.Fatalf("failed to write pod template: %v", err)
	}

	manager := newPodTemplateTestManager(templateFile)
	session := newPodTemplateTestSession()

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	assert.NoError(t, err)

	template := deployment.Spec.Template
	assert.Equal(t, "enabled", template.Annotations["example.com/template"])
	assert.Equal(t, "agent-session", template.Labels["workload-type"])
	assert.Equal(t, "test-session", template.Labels["agentapi.proxy/session-id"])
	assert.Equal(t, "agentapi-proxy", template.Labels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "agentapi-proxy-session", template.Spec.ServiceAccountName)
	assert.Equal(t, corev1.RestartPolicyAlways, template.Spec.RestartPolicy)
	assert.Equal(t, "agent-session", template.Spec.PriorityClassName)
	assert.Contains(t, volumeNames(template.Spec.Volumes), "extra-config")

	main := template.Spec.Containers[0]
	assert.Equal(t, "agentapi", main.Name)
	assert.Equal(t, []string{"/usr/bin/tini"}, main.Command)
	assert.Equal(t, []string{"-g", "--", "/bin/sh", "-c", `exec "${CCPLANT_BINARY_PATH:-ccplant}" agent-provisioner --socket /tmp/ccplant/provisioner.sock --lifecycle-host 0.0.0.0 --lifecycle-port 9001`}, main.Args)
	assert.Contains(t, main.Env, corev1.EnvVar{Name: "AGENTAPI_BIND_HOST", Value: "127.0.0.1"})
	for _, port := range main.Ports {
		assert.NotEqual(t, int32(9000), port.ContainerPort, "agent runtime port must remain loopback-only")
	}
	require.NotNil(t, main.LivenessProbe)
	require.NotNil(t, main.LivenessProbe.Exec)
	assert.Contains(t, main.LivenessProbe.Exec.Command, "--unix-socket")
	assert.Contains(t, main.LivenessProbe.Exec.Command, "/tmp/ccplant/provisioner.sock")
	assert.Contains(t, main.LivenessProbe.Exec.Command, "http://localhost/livez")
	require.NotNil(t, main.ReadinessProbe)
	require.NotNil(t, main.ReadinessProbe.Exec)
	assert.Contains(t, main.ReadinessProbe.Exec.Command, "--unix-socket")
	assert.Contains(t, main.ReadinessProbe.Exec.Command, "/tmp/ccplant/provisioner.sock")
	assert.Contains(t, main.ReadinessProbe.Exec.Command, "http://localhost/healthz")
	assert.Contains(t, main.Env, corev1.EnvVar{Name: "EXTRA_ENV", Value: "enabled"})
	assert.Contains(t, main.VolumeMounts, corev1.VolumeMount{Name: "extra-config", MountPath: "/etc/extra-config", ReadOnly: true})
	assert.Equal(t, resource.MustParse("250m"), main.Resources.Requests[corev1.ResourceCPU])
	assert.Equal(t, resource.MustParse("1500m"), main.Resources.Limits[corev1.ResourceCPU])
	assert.Contains(t, containerNames(template.Spec.Containers), "observer")
}

func TestDinDDaemonBindsOnlyToPodLoopback(t *testing.T) {
	manager := &KubernetesSessionManager{k8sConfig: &config.KubernetesSessionConfig{}}

	sidecar, mainEnv, _ := manager.buildDinDContainers(nil)

	require.NotNil(t, sidecar)
	assert.Contains(t, sidecar.Args, "--host=tcp://127.0.0.1:2375")
	assert.NotContains(t, sidecar.Args, "--host=tcp://0.0.0.0:2375")
	assert.Contains(t, mainEnv, corev1.EnvVar{Name: "DOCKER_HOST", Value: "tcp://127.0.0.1:2375"})
}

func TestDinDSidecarImage(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		want       string
	}{
		{name: "empty falls back to docker:dind", configured: "", want: "docker:dind"},
		{name: "version tag", configured: "docker:28.5.2-dind", want: "docker:28.5.2-dind"},
		{
			name:       "digest",
			configured: "docker:dind@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			want:       "docker:dind@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := &KubernetesSessionManager{k8sConfig: &config.KubernetesSessionConfig{DinDImage: tt.configured}}

			sidecar, _, _ := manager.buildDinDContainers(nil)

			require.NotNil(t, sidecar)
			assert.Equal(t, tt.want, sidecar.Image)
		})
	}
}

func TestSessionPodTemplateCannotMakeDinDPrivilegedOrEscapeUserNamespace(t *testing.T) {
	templateFile := filepath.Join(t.TempDir(), "session-pod-template.yaml")
	if err := os.WriteFile(templateFile, []byte(`
spec:
  hostUsers: true
  containers:
    - name: docker-dind
      command: ["sleep"]
      securityContext:
        privileged: true
`), 0o600); err != nil {
		t.Fatalf("failed to write pod template: %v", err)
	}
	manager := newPodTemplateTestManager(templateFile)
	manager.k8sConfig.DinDMode = config.KubernetesSessionDinDModePodUserNamespace
	session := newPodTemplateTestSession()
	session.request.Docker = &entities.DockerParams{Enabled: true}

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	require.NoError(t, err)
	require.NotNil(t, deployment.Spec.Template.Spec.HostUsers)
	assert.False(t, *deployment.Spec.Template.Spec.HostUsers)
	dind := findContainerByName(deployment.Spec.Template.Spec.Containers, "docker-dind")
	require.NotNil(t, dind)
	require.NotNil(t, dind.SecurityContext)
	require.NotNil(t, dind.SecurityContext.Privileged)
	assert.False(t, *dind.SecurityContext.Privileged)
	assert.Equal(t, []string{"/bin/sh", "-ec"}, dind.Command)
}

func TestBuildDeploymentFailsOnInvalidSessionPodTemplateFile(t *testing.T) {
	templateFile := filepath.Join(t.TempDir(), "session-pod-template.yaml")
	if err := os.WriteFile(templateFile, []byte("metadata:\n  annotations: ["), 0o600); err != nil {
		t.Fatalf("failed to write pod template: %v", err)
	}

	manager := newPodTemplateTestManager(templateFile)
	session := newPodTemplateTestSession()

	_, err := manager.buildDeployment(context.Background(), session, session.Request())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse session pod template file")
}

func TestBuildDeploymentIgnoresMissingSessionPodTemplateFile(t *testing.T) {
	manager := newPodTemplateTestManager(filepath.Join(t.TempDir(), "missing.yaml"))
	session := newPodTemplateTestSession()

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	assert.NoError(t, err)
	assert.Equal(t, "agentapi-proxy-session", deployment.Spec.Template.Spec.ServiceAccountName)
}

func TestBuildDeploymentAppliesSessionIsolation(t *testing.T) {
	manager := newPodTemplateTestManager("")
	manager.config.SessionManager.ID = "manager-1"
	manager.config.SessionManager.Allocation.LeaseName = "manager-release"
	manager.k8sConfig.DisableServiceLinks = true
	manager.k8sConfig.DisableServiceAccountToken = true

	deployment, err := manager.buildDeployment(context.Background(), newPodTemplateTestSession(), newPodTemplateTestSession().Request())
	assert.NoError(t, err)
	assert.Equal(t, "manager-1", deployment.Spec.Template.Labels["agentapi.proxy/session-manager-id"])
	assert.Equal(t, "manager-release", deployment.Spec.Template.Labels["agentapi.proxy/session-manager-release"])
	assert.NotNil(t, deployment.Spec.Template.Spec.EnableServiceLinks)
	assert.False(t, *deployment.Spec.Template.Spec.EnableServiceLinks)
	assert.NotNil(t, deployment.Spec.Template.Spec.AutomountServiceAccountToken)
	assert.False(t, *deployment.Spec.Template.Spec.AutomountServiceAccountToken)
}

func newPodTemplateTestManager(templateFile string) *KubernetesSessionManager {
	return &KubernetesSessionManager{
		config: &config.Config{},
		k8sConfig: &config.KubernetesSessionConfig{
			Namespace:              "test-ns",
			Image:                  "session-image:latest",
			ImagePullPolicy:        "IfNotPresent",
			BasePort:               9000,
			CPURequest:             "100m",
			CPULimit:               "1",
			MemoryRequest:          "128Mi",
			MemoryLimit:            "512Mi",
			SessionPodTemplateFile: templateFile,
		},
		namespace: "test-ns",
	}
}

func newPodTemplateTestSession() *KubernetesSession {
	return NewKubernetesSession(
		"test-session",
		&entities.RunServerRequest{UserID: "test-user"},
		"agentapi-session-test-session",
		"agentapi-session-test-session-svc",
		"agentapi-session-test-session-pvc",
		"test-ns",
		9000,
		nil,
		nil,
	)
}
