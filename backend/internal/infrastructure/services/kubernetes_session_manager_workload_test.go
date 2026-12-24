package services

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	coreallocation "github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func newWorkloadTestManager(t *testing.T, pvcEnabled bool) *KubernetesSessionManager {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}}
	k8sClient := fake.NewSimpleClientset(ns)
	cfg := &config.Config{
		KubernetesSession: config.KubernetesSessionConfig{
			Namespace:      "test-ns",
			Image:          "test-image:latest",
			BasePort:       9000,
			PVCEnabled:     boolPtrForTest(pvcEnabled),
			CPURequest:     "100m",
			CPULimit:       "1",
			MemoryRequest:  "128Mi",
			MemoryLimit:    "512Mi",
			PVCStorageSize: "1Gi",
		},
	}
	manager, err := NewKubernetesSessionManagerWithClient(cfg, false, logger.NewLogger(), k8sClient)
	if err != nil {
		t.Fatalf("Failed to create manager: %v", err)
	}
	return manager
}

func newWorkloadTestSession() *KubernetesSession {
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

func TestSessionEnvironmentReceivesOnlyScopedControlCredential(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.ProvisionerToken = "control-plane-secret"
	session := newWorkloadTestSession()

	env := manager.buildEnvVars(session, session.Request())
	values := make(map[string]string, len(env))
	for _, item := range env {
		values[item.Name] = item.Value
	}
	want := deriveSessionControlToken("control-plane-secret", session.ID())
	if values["AGENTAPI_ALLOCATED_SESSION_ID"] != session.ID() {
		t.Fatalf("allocated session ID = %q, want %q", values["AGENTAPI_ALLOCATED_SESSION_ID"], session.ID())
	}
	if values["PROVISIONER_TOKEN"] != want {
		t.Fatal("session-scoped provisioner credential was not injected")
	}
	if controlToken := values["SESSION_CONTROL_TOKEN"]; controlToken != want {
		t.Fatalf("session control credential = %q, want session-scoped token", controlToken)
	}
	if values["PROVISIONER_TOKEN"] == manager.k8sConfig.ProvisionerToken {
		t.Fatal("control-plane credential was exposed to the session environment")
	}
}

func assertOwnedByService(t *testing.T, obj metav1.Object, serviceName string) {
	t.Helper()
	owners := obj.GetOwnerReferences()
	if len(owners) != 1 {
		t.Fatalf("Expected one owner reference on %s, got %d: %+v", obj.GetName(), len(owners), owners)
	}
	if owners[0].APIVersion != "v1" || owners[0].Kind != "Service" || owners[0].Name != serviceName {
		t.Fatalf("Expected %s to be owned by Service %s, got %+v", obj.GetName(), serviceName, owners[0])
	}
}

func TestNormalizeProvisionSettingsKeepsPublicIdentityAndUsesManagerPersistence(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.config.SessionPersistence.Backend = "s3"
	original := &sessionsettings.SessionSettings{Session: sessionsettings.SessionMeta{
		ID:                 "public-session",
		PersistenceEnabled: false,
	}}

	normalized := manager.normalizeProvisionSettings(original)

	if normalized.Session.ID != "public-session" {
		t.Fatalf("session ID = %q, want stable public-session", normalized.Session.ID)
	}
	if !normalized.Session.PersistenceEnabled {
		t.Fatal("manager persistence must enable implicit restore")
	}
	if original.Session.ID != "public-session" || original.Session.PersistenceEnabled {
		t.Fatal("normalization mutated parent-owned settings")
	}
}

func TestVolumePersistenceUsesPerSessionWorkdirPVC(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.config.SessionPersistence.Backend = "volume"
	session := newWorkloadTestSession()
	if !manager.isPVCEnabled() {
		t.Fatal("volume persistence must enable the per-session workdir PVC")
	}
	env := manager.buildEnvVars(session, session.Request())
	for _, item := range env {
		if item.Name == "AGENTAPI_SESSION_STATE_VOLUME_PATH" {
			if item.Value != "/home/agentapi/workdir/.agentapi/session-state.tar.zst" {
				t.Fatalf("volume path = %q", item.Value)
			}
			return
		}
	}
	t.Fatal("session state volume path was not injected")
}

func TestGetSessionRepairsStockAdoptionMetadataFromService(t *testing.T) {
	manager := newWorkloadTestManager(t, true)
	manager.config.SessionPersistence.Backend = "volume"
	session := newWorkloadTestSession()
	session.SetUserID("")
	session.Request().AgentType = ""
	manager.sessions[session.ID()] = session

	_, err := manager.client.CoreV1().Services("test-ns").Create(context.Background(), &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      session.ServiceName(),
			Namespace: "test-ns",
			Labels: map[string]string{
				"agentapi.proxy/session-id": session.ID(),
				"agentapi.proxy/user-id":    "adopted-user",
			},
			Annotations: map[string]string{"agentapi.proxy/agent-type": "codex-acp"},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	restored := manager.GetSession(session.ID())
	if restored == nil {
		t.Fatal("session was not returned")
	}
	if restored.UserID() != "adopted-user" {
		t.Fatalf("user ID = %q, want adopted-user", restored.UserID())
	}
	ks, ok := restored.(*KubernetesSession)
	if !ok {
		t.Fatalf("session type = %T, want *KubernetesSession", restored)
	}
	if ks.Request().AgentType != "codex-acp" {
		t.Fatalf("agent type = %q, want codex-acp", ks.Request().AgentType)
	}
	if !manager.requiresSessionCheckpoint(ks) {
		t.Fatal("repaired ACP session must require a checkpoint")
	}
}

func TestSessionWorkloadReadyFallsBackToReadyPodWhenDeploymentStatusLags(t *testing.T) {
	manager := newWorkloadTestManager(t, true)
	session := newWorkloadTestSession()
	ctx := context.Background()

	_, err := manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: session.DeploymentName(), Namespace: "test-ns"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create deployment: %v", err)
	}
	_, err = manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      session.DeploymentName() + "-pod",
			Namespace: "test-ns",
			Labels:    map[string]string{"agentapi.proxy/session-id": session.ID()},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: corev1.ConditionTrue,
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create ready pod: %v", err)
	}

	ready, err := manager.isSessionWorkloadReady(ctx, session)
	if err != nil {
		t.Fatalf("isSessionWorkloadReady() error = %v", err)
	}
	if !ready {
		t.Fatal("Expected ready Pod to make workload ready while Deployment status lags")
	}
}

func TestCreateSessionWorkloadWithoutPVCUsesPodRestartPolicyNever(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	session := newWorkloadTestSession()

	if err := manager.createSessionWorkload(context.Background(), session, session.Request()); err != nil {
		t.Fatalf("Failed to create workload: %v", err)
	}

	pod, err := manager.client.CoreV1().Pods("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected pod to be created: %v", err)
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("Expected restartPolicy Never, got %s", pod.Spec.RestartPolicy)
	}
	if pod.Spec.Volumes[0].PersistentVolumeClaim != nil {
		t.Fatal("Expected workdir volume to avoid PVC when PVC is disabled")
	}
	if pod.Spec.Volumes[0].EmptyDir == nil {
		t.Fatal("Expected workdir volume to use EmptyDir when PVC is disabled")
	}

	deployments, err := manager.client.AppsV1().Deployments("test-ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("Failed to list deployments: %v", err)
	}
	if len(deployments.Items) != 0 {
		t.Fatalf("Expected no deployments, got %d", len(deployments.Items))
	}
}

func TestCreateSessionWorkloadWithoutPVCKeepsPodRestartPolicyNeverWithExecutor(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.CLIImage = "example/cli:v1"
	manager.k8sConfig.ExecutorEnabled = true
	session := newWorkloadTestSession()

	if err := manager.createSessionWorkload(context.Background(), session, session.Request()); err != nil {
		t.Fatalf("Failed to create workload: %v", err)
	}

	pod, err := manager.client.CoreV1().Pods("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected pod to be created: %v", err)
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("Expected restartPolicy Never, got %s", pod.Spec.RestartPolicy)
	}
	executor := findContainerByName(pod.Spec.InitContainers, "executor")
	if executor == nil || executor.RestartPolicy == nil || *executor.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Fatalf("executor restartPolicy = %v, want Always", executor)
	}
}

func TestBuildDeploymentMountsGitHubConfigSecretWithoutAuthentication(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.GitHubConfigSecretName = "github-config"
	session := newWorkloadTestSession()

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	if err != nil {
		t.Fatalf("buildDeployment() error = %v", err)
	}

	envFrom := deployment.Spec.Template.Spec.Containers[0].EnvFrom
	if len(envFrom) != 1 {
		t.Fatalf("EnvFrom = %+v, want only github-config", envFrom)
	}
	if envFrom[0].SecretRef == nil || envFrom[0].SecretRef.Name != "github-config" {
		t.Fatalf("EnvFrom[0] = %+v, want github-config SecretRef", envFrom[0])
	}
	if envFrom[0].SecretRef.Optional == nil || !*envFrom[0].SecretRef.Optional {
		t.Fatalf("github-config SecretRef Optional = %v, want true", envFrom[0].SecretRef.Optional)
	}
}

func TestBuildDeploymentAllowsEmptySessionContainerResources(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.CPURequest = ""
	manager.k8sConfig.CPULimit = ""
	manager.k8sConfig.MemoryRequest = ""
	manager.k8sConfig.MemoryLimit = ""
	session := newWorkloadTestSession()
	session.request.Docker = &entities.DockerParams{Enabled: true}

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agentapi", "docker-dind"} {
		container := findContainerByName(deployment.Spec.Template.Spec.Containers, name)
		if container == nil {
			t.Fatalf("%s container not found", name)
		}
		if len(container.Resources.Requests) != 0 || len(container.Resources.Limits) != 0 {
			t.Errorf("%s resources = %#v, want no requests or limits", name, container.Resources)
		}
	}
}

func TestBuildDeploymentRunsDinDWithoutPrivilegedInPodUserNamespace(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.DinDMode = config.KubernetesSessionDinDModePodUserNamespace
	session := newWorkloadTestSession()
	session.request.Docker = &entities.DockerParams{Enabled: true}

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	if err != nil {
		t.Fatal(err)
	}
	spec := deployment.Spec.Template.Spec
	if spec.HostUsers == nil || *spec.HostUsers {
		t.Fatalf("hostUsers = %v, want false", spec.HostUsers)
	}
	if spec.RuntimeClassName != nil {
		t.Fatalf("runtimeClassName = %v, want cluster default", spec.RuntimeClassName)
	}
	dind := findContainerByName(spec.Containers, "docker-dind")
	if dind == nil {
		t.Fatal("docker-dind container not found")
	}
	security := dind.SecurityContext
	if security == nil {
		t.Fatal("docker-dind securityContext is nil")
	}
	if security.Privileged == nil || *security.Privileged {
		t.Fatalf("privileged = %v, want false", security.Privileged)
	}
	if security.RunAsUser == nil || *security.RunAsUser != 0 {
		t.Fatalf("runAsUser = %v, want namespace-local root", security.RunAsUser)
	}
	if security.RunAsGroup == nil || *security.RunAsGroup != 0 {
		t.Fatalf("runAsGroup = %v, want namespace-local root group", security.RunAsGroup)
	}
	if security.Capabilities == nil || !reflect.DeepEqual(security.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Fatalf("dropped capabilities = %#v, want ALL", security.Capabilities)
	}
	for _, capability := range []corev1.Capability{"SYS_ADMIN", "NET_ADMIN", "SETUID", "SETGID"} {
		if !slices.Contains(security.Capabilities.Add, capability) {
			t.Fatalf("added capabilities = %#v, missing %s", security.Capabilities.Add, capability)
		}
	}
	if security.ProcMount == nil || *security.ProcMount != corev1.UnmaskedProcMount {
		t.Fatalf("procMount = %#v, want Unmasked", security.ProcMount)
	}
	if security.SeccompProfile == nil || security.SeccompProfile.Type != corev1.SeccompProfileTypeUnconfined {
		t.Fatalf("seccompProfile = %#v, want Unconfined", security.SeccompProfile)
	}
	if security.AppArmorProfile == nil || security.AppArmorProfile.Type != corev1.AppArmorProfileTypeUnconfined {
		t.Fatalf("appArmorProfile = %#v, want Unconfined", security.AppArmorProfile)
	}
	if got := dind.Command; !reflect.DeepEqual(got, []string{"/bin/sh", "-ec"}) {
		t.Fatalf("command = %v, want bootstrap shell", got)
	}

	plain := newWorkloadTestSession()
	plainDeployment, err := manager.buildDeployment(context.Background(), plain, plain.Request())
	if err != nil {
		t.Fatal(err)
	}
	if plainDeployment.Spec.Template.Spec.HostUsers != nil {
		t.Fatalf("non-DinD hostUsers = %v, want unset", plainDeployment.Spec.Template.Spec.HostUsers)
	}
}

func TestBuildDeploymentUsesPrivilegedDinDByDefault(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	session := newWorkloadTestSession()
	session.request.Docker = &entities.DockerParams{Enabled: true}

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	if err != nil {
		t.Fatal(err)
	}
	spec := deployment.Spec.Template.Spec
	if spec.HostUsers != nil {
		t.Fatalf("hostUsers = %v, want unset", spec.HostUsers)
	}
	dind := findContainerByName(spec.Containers, "docker-dind")
	if dind == nil || dind.SecurityContext == nil {
		t.Fatal("docker-dind container or securityContext not found")
	}
	if dind.SecurityContext.Privileged == nil || !*dind.SecurityContext.Privileged {
		t.Fatalf("privileged = %v, want true", dind.SecurityContext.Privileged)
	}
	if len(dind.Command) != 0 {
		t.Fatalf("command = %v, want image entrypoint", dind.Command)
	}
	if slices.Contains(dind.Args, "--storage-driver=vfs") {
		t.Fatalf("args = %v, privileged mode must use the image's default storage driver", dind.Args)
	}
}

func TestBuildDeploymentPreparesPersistentWorkdirPermissions(t *testing.T) {
	t.Run("PVC", func(t *testing.T) {
		manager := newWorkloadTestManager(t, true)
		deployment, err := manager.buildDeployment(context.Background(), newWorkloadTestSession(), newWorkloadTestSession().Request())
		if err != nil {
			t.Fatal(err)
		}

		init := findContainerByName(deployment.Spec.Template.Spec.InitContainers, "prepare-workdir-permissions")
		if init == nil {
			t.Fatalf("initContainers = %#v, want workdir permission preparation", deployment.Spec.Template.Spec.InitContainers)
		}
		if got, want := init.Command, []string{"chown", "-R", "999:999", "/home/agentapi/workdir"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("command = %#v, want %#v", got, want)
		}
		if init.SecurityContext == nil || init.SecurityContext.RunAsUser == nil || *init.SecurityContext.RunAsUser != 0 {
			t.Fatalf("securityContext = %#v, want root user", init.SecurityContext)
		}
		if !hasMount(init.VolumeMounts, "workdir", "/home/agentapi/workdir", "") {
			t.Fatalf("mounts = %#v, want workdir mount", init.VolumeMounts)
		}
	})

	t.Run("ephemeral", func(t *testing.T) {
		manager := newWorkloadTestManager(t, false)
		deployment, err := manager.buildDeployment(context.Background(), newWorkloadTestSession(), newWorkloadTestSession().Request())
		if err != nil {
			t.Fatal(err)
		}
		if init := findContainerByName(deployment.Spec.Template.Spec.InitContainers, "prepare-workdir-permissions"); init != nil {
			t.Fatalf("unexpected workdir permission init container: %#v", init)
		}
	})
}

func TestBuildDeploymentAddsMemoryIsolatedExecutor(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.CLIImage = "example/cli:v1"
	manager.k8sConfig.ExecutorEnabled = true
	manager.k8sConfig.ExecutorMemoryRequest = "256Mi"
	manager.k8sConfig.ExecutorMemoryLimit = "2Gi"
	session := newWorkloadTestSession()

	deployment, err := manager.buildDeployment(context.Background(), session, session.Request())
	if err != nil {
		t.Fatal(err)
	}
	containers := deployment.Spec.Template.Spec.Containers
	executor := findContainerByName(deployment.Spec.Template.Spec.InitContainers, "executor")
	if executor == nil {
		t.Fatalf("initContainers = %#v, want executor native sidecar", deployment.Spec.Template.Spec.InitContainers)
	}
	if executor.RestartPolicy == nil || *executor.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Fatalf("executor restartPolicy = %v, want Always", executor.RestartPolicy)
	}
	if got := executor.Resources.Limits.Memory().String(); got != "2Gi" {
		t.Fatalf("executor memory limit = %q", got)
	}
	main := containers[0]
	if !hasEnvValue(main.Env, "CCPLANT_EXECUTOR_REQUIRED", "1") {
		t.Fatal("agent container does not require the executor")
	}
	if !hasEnvValue(main.Env, "XDG_RUNTIME_DIR", defaultHerdrRuntimePath) {
		t.Fatal("agent container does not use the shared herdr runtime directory")
	}
	if !hasEnvValue(executor.Env, "XDG_RUNTIME_DIR", defaultHerdrRuntimePath) {
		t.Fatal("executor container does not use the shared herdr runtime directory")
	}
	if !hasMount(main.VolumeMounts, "herdr-runtime", defaultHerdrRuntimePath, "") {
		t.Fatalf("agent mounts = %#v, want shared herdr runtime", main.VolumeMounts)
	}
	if !hasMount(executor.VolumeMounts, "herdr-runtime", defaultHerdrRuntimePath, "") {
		t.Fatalf("executor mounts = %#v, want shared herdr runtime", executor.VolumeMounts)
	}
	if !hasMount(main.VolumeMounts, "agent-local-sockets", filepath.Dir(provisionerSocketPath), "") {
		t.Fatalf("agent mounts = %#v, want shared local sockets", main.VolumeMounts)
	}
	if !hasMount(executor.VolumeMounts, "agent-local-sockets", filepath.Dir(agentSocketPath), "") {
		t.Fatalf("executor mounts = %#v, want shared local agent socket", executor.VolumeMounts)
	}
	if !hasEnvValue(executor.Env, "AGENTAPI_LOCAL_SOCKET", agentSocketPath) {
		t.Fatal("executor does not use the shared local agent socket")
	}
	prepareSockets := findContainerByName(deployment.Spec.Template.Spec.InitContainers, "prepare-agent-local-sockets")
	if prepareSockets == nil {
		t.Fatal("initContainers do not prepare shared local socket permissions")
	}
	if !hasMount(prepareSockets.VolumeMounts, "agent-local-sockets", filepath.Dir(provisionerSocketPath), "") {
		t.Fatalf("socket preparation mounts = %#v, want shared local sockets", prepareSockets.VolumeMounts)
	}
	if !hasMount(main.VolumeMounts, "ccplant-cli", "/bin/bash", "ccplant") {
		t.Fatalf("agent mounts = %#v, want ccplant mounted over /bin/bash", main.VolumeMounts)
	}
	if !hasMount(main.VolumeMounts, "dot-docker", "/home/agentapi/.docker", "") {
		t.Fatalf("agent mounts = %#v, want shared Docker config", main.VolumeMounts)
	}
	if hasMount(executor.VolumeMounts, "dot-docker", "/home/agentapi/.docker", "") {
		t.Fatalf("executor mounts = %#v, must not expose Docker credentials", executor.VolumeMounts)
	}
	if !hasMount(executor.VolumeMounts, "workdir", "/home/agentapi/workdir/repo", "repo") {
		t.Fatalf("executor mounts = %#v, want repository-only workdir mount", executor.VolumeMounts)
	}
	for path, subPath := range map[string]string{
		"/home/agentapi/.codex":         "codex",
		"/home/agentapi/.claude":        "claude",
		"/home/agentapi/.claude.json":   "claude.json",
		"/home/agentapi/.docker":        "docker",
		"/home/agentapi/.config/gcloud": "gcloud",
		"/home/agentapi/.ccplant":       "ccplant",
	} {
		if !hasMount(executor.VolumeMounts, "executor-private-home", path, subPath) {
			t.Fatalf("executor mounts = %#v, want private overlay for %s", executor.VolumeMounts, path)
		}
	}
	for _, privatePath := range []string{
		"/session-settings",
		"/notification-subscriptions-source",
	} {
		for _, mount := range executor.VolumeMounts {
			if mount.MountPath == privatePath {
				t.Fatalf("executor mount %s exposes agent-private data: %#v", privatePath, mount)
			}
		}
	}
}

func hasEnvValue(env []corev1.EnvVar, name, value string) bool {
	for _, item := range env {
		if item.Name == name && item.Value == value {
			return true
		}
	}
	return false
}

func hasMount(mounts []corev1.VolumeMount, name, path, subPath string) bool {
	for _, mount := range mounts {
		if mount.Name == name && mount.MountPath == path && mount.SubPath == subPath {
			return true
		}
	}
	return false
}

func TestCreateSessionWorkloadWithPVCUsesDeploymentRestartPolicyAlways(t *testing.T) {
	manager := newWorkloadTestManager(t, true)
	session := newWorkloadTestSession()

	if err := manager.createSessionWorkload(context.Background(), session, session.Request()); err != nil {
		t.Fatalf("Failed to create workload: %v", err)
	}

	deployment, err := manager.client.AppsV1().Deployments("test-ns").Get(context.Background(), session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected deployment to be created: %v", err)
	}
	if deployment.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyAlways {
		t.Fatalf("Expected restartPolicy Always, got %s", deployment.Spec.Template.Spec.RestartPolicy)
	}
	if deployment.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim == nil {
		t.Fatal("Expected workdir volume to mount PVC when PVC is enabled")
	}

	pods, err := manager.client.CoreV1().Pods("test-ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("Failed to list pods: %v", err)
	}
	if len(pods.Items) != 0 {
		t.Fatalf("Expected no standalone pods, got %d", len(pods.Items))
	}
}

func TestSessionResourcesUseServiceOwnerReferenceWithoutPVC(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	session := newWorkloadTestSession()
	ctx := context.Background()

	if err := manager.createService(ctx, session); err != nil {
		t.Fatalf("Failed to create service: %v", err)
	}
	if err := manager.createSessionWorkload(ctx, session, session.Request()); err != nil {
		t.Fatalf("Failed to create workload: %v", err)
	}
	if err := manager.createOneshotSettingsSecret(ctx, session); err != nil {
		t.Fatalf("Failed to create oneshot settings secret: %v", err)
	}
	settings := &sessionsettings.SessionSettings{}
	session.SetProvisionSettings(settings)
	if err := manager.CreateProvisionRequest(ctx, session); err != nil {
		t.Fatalf("Failed to create provision request: %v", err)
	}
	if err := manager.createSessionSettingsSecretFromSettings(ctx, session, session.Request(), settings); err != nil {
		t.Fatalf("Failed to create session settings secret: %v", err)
	}

	pod, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected pod to be created: %v", err)
	}
	assertOwnedByService(t, pod, session.ServiceName())

	for _, secretName := range []string{
		session.ServiceName() + "-oneshot-settings",
		"agentapi-provision-request-" + session.ID(),
		"agentapi-session-" + session.ID() + "-settings",
	} {
		secret, err := manager.client.CoreV1().Secrets("test-ns").Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("Expected secret %s to be created: %v", secretName, err)
		}
		assertOwnedByService(t, secret, session.ServiceName())
	}
}

func TestSessionResourcesUseServiceOwnerReferenceWithPVC(t *testing.T) {
	manager := newWorkloadTestManager(t, true)
	session := newWorkloadTestSession()
	ctx := context.Background()

	if err := manager.createService(ctx, session); err != nil {
		t.Fatalf("Failed to create service: %v", err)
	}
	if err := manager.createPVC(ctx, session); err != nil {
		t.Fatalf("Failed to create PVC: %v", err)
	}
	if err := manager.createSessionWorkload(ctx, session, session.Request()); err != nil {
		t.Fatalf("Failed to create workload: %v", err)
	}

	pvc, err := manager.client.CoreV1().PersistentVolumeClaims("test-ns").Get(ctx, session.PVCName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected PVC to be created: %v", err)
	}
	assertOwnedByService(t, pvc, session.ServiceName())

	deployment, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, session.DeploymentName(), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Expected deployment to be created: %v", err)
	}
	assertOwnedByService(t, deployment, session.ServiceName())
}

func TestDeleteSessionResourcesDeletesAllSessionLabeledSecrets(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	session := newWorkloadTestSession()
	ctx := context.Background()

	for _, secret := range []*corev1.Secret{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "agentapi-provision-request-" + session.ID(),
				Namespace: "test-ns",
				Labels: map[string]string{
					"agentapi.proxy/session-id":        session.ID(),
					"agentapi.proxy/provision-request": "true",
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "agentapi-session-configuration-deadbeef",
				Namespace: "test-ns",
				Labels:    map[string]string{"agentapi.proxy/session-id": session.ID()},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-session-secret",
				Namespace: "test-ns",
				Labels:    map[string]string{"agentapi.proxy/session-id": "other-session"},
			},
		},
	} {
		if _, err := manager.client.CoreV1().Secrets("test-ns").Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create Secret %s: %v", secret.Name, err)
		}
	}

	if err := manager.deleteSessionResources(ctx, session); err != nil {
		t.Fatalf("deleteSessionResources() error = %v", err)
	}

	for _, name := range []string{"agentapi-provision-request-" + session.ID(), "agentapi-session-configuration-deadbeef"} {
		if _, err := manager.client.CoreV1().Secrets("test-ns").Get(ctx, name, metav1.GetOptions{}); !errors.IsNotFound(err) {
			t.Errorf("expected session Secret %s to be deleted, got %v", name, err)
		}
	}
	if _, err := manager.client.CoreV1().Secrets("test-ns").Get(ctx, "other-session-secret", metav1.GetOptions{}); err != nil {
		t.Errorf("expected another session's Secret to remain, got %v", err)
	}
}

func TestPurgeStockSessionsDeletesMixedWorkloadKindsAndPVC(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	sessionID := "stock-session"
	name := "agentapi-session-" + sessionID
	orphanSessionID := "orphan-stock-session"
	orphanName := "agentapi-session-" + orphanSessionID
	labels := map[string]string{
		"app.kubernetes.io/managed-by":      "agentapi-proxy",
		"agentapi.proxy/stock":              "true",
		"agentapi.proxy/session-id":         sessionID,
		"agentapi.proxy/capability-sandbox": "false",
		"agentapi.proxy/capability-dind":    "false",
	}

	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-svc",
			Namespace: "test-ns",
			Labels:    labels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create stock service: %v", err)
	}
	_, err = manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "test-ns",
			Labels:    labels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create legacy stock deployment: %v", err)
	}
	_, err = manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "test-ns",
			Labels:    labels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create stock pod: %v", err)
	}
	_, err = manager.client.CoreV1().PersistentVolumeClaims("test-ns").Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-pvc",
			Namespace: "test-ns",
			Labels:    labels,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create legacy stock PVC: %v", err)
	}
	orphanLabels := map[string]string{
		"app.kubernetes.io/managed-by":      "agentapi-proxy",
		"agentapi.proxy/stock":              "true",
		"agentapi.proxy/session-id":         orphanSessionID,
		"agentapi.proxy/capability-sandbox": "false",
		"agentapi.proxy/capability-dind":    "false",
	}
	_, err = manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      orphanName,
			Namespace: "test-ns",
			Labels:    orphanLabels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create orphaned stock deployment: %v", err)
	}
	_, err = manager.client.CoreV1().PersistentVolumeClaims("test-ns").Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      orphanName + "-pvc",
			Namespace: "test-ns",
			Labels:    orphanLabels,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create orphaned stock PVC: %v", err)
	}

	if err := manager.PurgeStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStockSessions failed: %v", err)
	}

	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name+"-svc", metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected service to be deleted, got err=%v", err)
	}
	if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, name, metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected deployment to be deleted, got err=%v", err)
	}
	if _, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, name, metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected pod to be deleted, got err=%v", err)
	}
	if _, err := manager.client.CoreV1().PersistentVolumeClaims("test-ns").Get(ctx, name+"-pvc", metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected PVC to be deleted, got err=%v", err)
	}
	if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, orphanName, metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected orphaned deployment to be deleted, got err=%v", err)
	}
	if _, err := manager.client.CoreV1().PersistentVolumeClaims("test-ns").Get(ctx, orphanName+"-pvc", metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("Expected orphaned PVC to be deleted, got err=%v", err)
	}
}

func TestStockInventoryIsScopedToSessionManager(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.config.SessionManager.ID = "manager-a"
	ctx := context.Background()

	for _, managerID := range []string{"manager-a", "manager-b"} {
		sessionID := "stock-" + managerID
		name := "agentapi-session-" + sessionID
		resourceLabels := map[string]string{
			"app.kubernetes.io/name":            "agentapi-session",
			"app.kubernetes.io/managed-by":      "agentapi-proxy",
			"agentapi.proxy/session-id":         sessionID,
			"agentapi.proxy/session-manager-id": managerID,
			"agentapi.proxy/stock":              "true",
			"agentapi.proxy/capability-sandbox": "true",
			"agentapi.proxy/capability-dind":    "false",
		}
		if _, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: "test-ns", Labels: resourceLabels},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create stock Service for %s: %v", managerID, err)
		}
		if _, err := manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test-ns", Labels: resourceLabels},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create stock Deployment for %s: %v", managerID, err)
		}
	}

	count, err := manager.CountStockSessions(ctx, false)
	if err != nil {
		t.Fatalf("CountStockSessions() error = %v", err)
	}
	if count != 1 {
		t.Fatalf("CountStockSessions() = %d, want 1", count)
	}
	stock, err := manager.findStockSession(ctx, coreallocation.Requirements{})
	if err != nil {
		t.Fatalf("findStockSession() error = %v", err)
	}
	if stock == nil || stock.Labels["agentapi.proxy/session-manager-id"] != "manager-a" {
		t.Fatalf("findStockSession() = %#v, want manager-a stock", stock)
	}

	if err := manager.PurgeStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStockSessions() error = %v", err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-stock-manager-a-svc", metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("manager-a stock Service should be deleted, got %v", err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-stock-manager-b-svc", metav1.GetOptions{}); err != nil {
		t.Fatalf("manager-b stock Service should remain, got %v", err)
	}
	if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, "agentapi-session-stock-manager-b", metav1.GetOptions{}); err != nil {
		t.Fatalf("manager-b stock Deployment should remain, got %v", err)
	}
}

func TestPurgeStockSessionsKeepsAdoptedSessionWithStaleStockWorkloadLabels(t *testing.T) {
	manager := newWorkloadTestManager(t, true)
	ctx := context.Background()
	sessionID := "adopted-stock-session"
	name := "agentapi-session-" + sessionID

	adoptedServiceLabels := map[string]string{
		"app.kubernetes.io/name":       "agentapi-session",
		"app.kubernetes.io/managed-by": "agentapi-proxy",
		"agentapi.proxy/session-id":    sessionID,
		"agentapi.proxy/user-id":       "test-user",
		"agentapi.proxy/scope":         "user",
	}
	staleStockLabels := map[string]string{
		"app.kubernetes.io/name":            "agentapi-session",
		"app.kubernetes.io/managed-by":      "agentapi-proxy",
		"agentapi.proxy/session-id":         sessionID,
		"agentapi.proxy/stock":              "true",
		"agentapi.proxy/capability-sandbox": "false",
		"agentapi.proxy/capability-dind":    "false",
	}

	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-svc",
			Namespace: "test-ns",
			Labels:    adoptedServiceLabels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create adopted service: %v", err)
	}
	_, err = manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "test-ns",
			Labels:    staleStockLabels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create stale-labeled deployment: %v", err)
	}
	_, err = manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "test-ns",
			Labels:    staleStockLabels,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create stale-labeled pod: %v", err)
	}
	_, err = manager.client.CoreV1().PersistentVolumeClaims("test-ns").Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-pvc",
			Namespace: "test-ns",
			Labels:    staleStockLabels,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Failed to create stale-labeled PVC: %v", err)
	}

	if err := manager.PurgeStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStockSessions failed: %v", err)
	}

	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name+"-svc", metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected adopted service to remain, got err=%v", err)
	}
	if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected stale-labeled deployment to remain, got err=%v", err)
	}
	if _, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected stale-labeled pod to remain, got err=%v", err)
	}
	if _, err := manager.client.CoreV1().PersistentVolumeClaims("test-ns").Get(ctx, name+"-pvc", metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected stale-labeled PVC to remain, got err=%v", err)
	}
}

func TestPurgeStockSessionsKeepsAllocatedSessionWithStaleStockServiceLabel(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stockState   string
		secretLabels map[string]string
		parentRunner bool
	}{
		{
			name:       "session settings",
			stockState: "true",
			secretLabels: map[string]string{
				"agentapi.proxy/resource": "session-settings",
			},
		},
		{
			name:       "provision request",
			stockState: "claiming",
			secretLabels: map[string]string{
				"agentapi.proxy/provision-request": "true",
			},
		},
		{
			name:         "parent runner allocation",
			stockState:   "true",
			parentRunner: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := newWorkloadTestManager(t, false)
			ctx := context.Background()
			sessionID := "allocated-stock-session"
			name := "agentapi-session-" + sessionID
			if tc.parentRunner {
				parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if got := r.Header.Get("Authorization"); got != "Bearer manager-token" {
						t.Errorf("Authorization = %q", got)
					}
					_, _ = w.Write([]byte(`{"allocated_runner_ids":["` + sessionID + `"]}`))
				}))
				t.Cleanup(parent.Close)
				manager.ConfigureSessionRunnerPool(parent.URL, "manager-a", "manager-token", "test-pool")
			}
			stockLabels := map[string]string{
				"app.kubernetes.io/name":       "agentapi-session",
				"app.kubernetes.io/managed-by": "agentapi-proxy",
				"agentapi.proxy/session-id":    sessionID,
				"agentapi.proxy/stock":         tc.stockState,
			}

			if _, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: "test-ns", Labels: stockLabels},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatalf("Failed to create stale-labeled service: %v", err)
			}
			if _, err := manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test-ns", Labels: stockLabels},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatalf("Failed to create stale-labeled pod: %v", err)
			}

			if tc.secretLabels != nil {
				secretLabels := map[string]string{"agentapi.proxy/session-id": sessionID}
				for key, value := range tc.secretLabels {
					secretLabels[key] = value
				}
				if _, err := manager.client.CoreV1().Secrets("test-ns").Create(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: name + "-allocation-proof", Namespace: "test-ns", Labels: secretLabels},
				}, metav1.CreateOptions{}); err != nil {
					t.Fatalf("Failed to create allocation artifact: %v", err)
				}
			}

			if err := manager.PurgeStockSessions(ctx); err != nil {
				t.Fatalf("PurgeStockSessions failed: %v", err)
			}
			if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name+"-svc", metav1.GetOptions{}); err != nil {
				t.Fatalf("Expected allocated service to remain, got err=%v", err)
			}
			if _, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, name, metav1.GetOptions{}); err != nil {
				t.Fatalf("Expected allocated pod to remain, got err=%v", err)
			}
		})
	}
}

func TestPurgeStaleStockSessionsUsesEffectiveSessionPodTemplateHash(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	currentHash, err := manager.stockPodTemplateHash(ctx, false)
	if err != nil {
		t.Fatalf("Failed to calculate current stock template hash: %v", err)
	}

	for _, tc := range []struct {
		id   string
		hash string
	}{
		{id: "current-stock", hash: currentHash},
		{id: "stale-stock", hash: "old-hash"},
		{id: "legacy-stock"},
	} {
		name := "agentapi-session-" + tc.id
		labels := map[string]string{
			"app.kubernetes.io/managed-by": "agentapi-proxy",
			"agentapi.proxy/stock":         "true",
			"agentapi.proxy/session-id":    tc.id,
		}
		if tc.hash != "" {
			labels[stockPodTemplateHashLabel] = tc.hash
		}
		_, err = manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: "test-ns", Labels: labels},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("Failed to create stock service %s: %v", tc.id, err)
		}
		_, err = manager.client.AppsV1().Deployments("test-ns").Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test-ns", Labels: labels},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("Failed to create stock deployment %s: %v", tc.id, err)
		}
	}

	if err := manager.PurgeStaleStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStaleStockSessions failed: %v", err)
	}

	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-current-stock-svc", metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected current stock service to remain, got err=%v", err)
	}
	if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, "agentapi-session-current-stock", metav1.GetOptions{}); err != nil {
		t.Fatalf("Expected current stock deployment to remain, got err=%v", err)
	}
	for _, id := range []string{"stale-stock", "legacy-stock"} {
		name := "agentapi-session-" + id
		if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name+"-svc", metav1.GetOptions{}); !errors.IsNotFound(err) {
			t.Fatalf("Expected stale service %s to be deleted, got err=%v", id, err)
		}
		if _, err := manager.client.AppsV1().Deployments("test-ns").Get(ctx, name, metav1.GetOptions{}); !errors.IsNotFound(err) {
			t.Fatalf("Expected stale deployment %s to be deleted, got err=%v", id, err)
		}
	}
}

func TestPurgeStaleStockSessionsDoesNotReconcilePoolStock(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "pool-runner"

	name := "agentapi-session-" + sessionID
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "agentapi-proxy",
		"agentapi.proxy/stock":         "true",
		"agentapi.proxy/session-id":    sessionID,
		"agentapi.proxy/session-pool":  "test-pool",
		stockPodTemplateHashLabel:      "old-hash",
	}
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: "test-ns", Labels: labels},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test-ns", Labels: labels},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.PurgeStaleStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStaleStockSessions failed: %v", err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name+"-svc", metav1.GetOptions{}); err != nil {
		t.Fatalf("allocated pool service was deleted: %v", err)
	}
	if _, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("pool pod was deleted by local stock reconciliation: %v", err)
	}
}

func TestClaimPoolStockSessionRemovesServiceStockLabel(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "claimed-runner"
	name := "agentapi-session-" + sessionID + "-svc"
	_, err := manager.client.CoreV1().Secrets("test-ns").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + sessionID + "-runner", Namespace: "test-ns"},
		Data:       map[string][]byte{"runner-token": []byte("runner-token")},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, name, "", "test-ns", 9000, cancel, nil)
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err = manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test-ns", Labels: map[string]string{
			"app.kubernetes.io/managed-by": "agentapi-proxy",
			"agentapi.proxy/session-id":    sessionID,
			"agentapi.proxy/session-pool":  "test-pool",
			"agentapi.proxy/stock":         "true",
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + sessionID, Namespace: "test-ns", Labels: map[string]string{
			"agentapi.proxy/session-id": sessionID,
			"agentapi.proxy/stock":      "true",
			"agentapi.proxy/user-id":    "",
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	enabled := true
	claimedSettings := &sessionsettings.SessionSettings{
		Session: sessionsettings.SessionMeta{ID: "public-session", UserID: "alice", Scope: "user", AgentType: "codex-acp", AutoSuspendEnabled: &enabled, AutoSuspendMinutes: 1},
		ParentRuntime: &sessionsettings.ParentRuntimeConfig{
			Enabled: true, Endpoint: "https://parent.example.com", SessionID: "public-session",
			ManagerID: "manager-a", Token: "runtime-token", Generation: 1,
		},
	}
	if err := manager.ClaimPoolStockSession(ctx, sessionID, "wrong-token", claimedSettings); err != ErrInvalidRunnerToken {
		t.Fatalf("wrong-token error = %v", err)
	}
	if err := manager.ClaimPoolStockSession(ctx, sessionID, "runner-token", claimedSettings); err != nil {
		t.Fatal(err)
	}
	svc, err := manager.client.CoreV1().Services("test-ns").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Labels["agentapi.proxy/stock"]; ok {
		t.Fatalf("stock label remains after pool claim: %v", svc.Labels)
	}
	if svc.Labels["agentapi.proxy/session-pool"] != "test-pool" {
		t.Fatalf("pool label changed after claim: %v", svc.Labels)
	}
	if svc.Labels["agentapi.proxy/user-id"] != "alice" || svc.Labels["agentapi.proxy/scope"] != "user" {
		t.Fatalf("service identity labels = %v, want alice/user", svc.Labels)
	}
	if svc.Annotations[sessionSuspendAtAnnotation] == "" {
		t.Fatalf("claimed runner missing suspend timer: %#v", svc.Annotations)
	}
	pod, err := manager.client.CoreV1().Pods("test-ns").Get(ctx, "agentapi-session-"+sessionID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pod.Labels["agentapi.proxy/user-id"] != "alice" || pod.Labels["agentapi.proxy/scope"] != "user" {
		t.Fatalf("pod identity labels = %v, want alice/user", pod.Labels)
	}
	credential, err := manager.client.CoreV1().Secrets("test-ns").Get(ctx, "agentapi-session-"+sessionID+"-runner", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if credential.Labels["agentapi.proxy/user-id"] != "alice" || credential.Labels["agentapi.proxy/scope"] != "user" {
		t.Fatalf("runner credential identity labels = %v, want alice/user", credential.Labels)
	}
	persisted, err := manager.CurrentSessionSettings(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ParentRuntime == nil || persisted.ParentRuntime.SessionID != "public-session" {
		t.Fatalf("parent runtime was not persisted: %#v", persisted.ParentRuntime)
	}
}

func TestApplyRunnerAllocationMetadataPersistsAgentType(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "allocated-runner"
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, "agentapi-session-"+sessionID+"-svc", "", "test-ns", 9000, nil, nil)
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.ApplyRunnerAllocationMetadata(ctx, sessionID, sessionsettings.SessionMeta{AgentType: "claude-acp"}); err != nil {
		t.Fatal(err)
	}
	if session.Request().AgentType != "claude-acp" {
		t.Fatalf("agent type = %q", session.Request().AgentType)
	}
	svc, err := manager.client.CoreV1().Services("test-ns").Get(ctx, session.ServiceName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Annotations["agentapi.proxy/agent-type"] != "claude-acp" {
		t.Fatalf("agent type annotation = %q", svc.Annotations["agentapi.proxy/agent-type"])
	}
}

func TestRefreshRunnerSessionStatusUsesCanonicalSuspendState(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "suspended-runner"
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, "agentapi-session-"+sessionID+"-svc", "", "test-ns", 9000, nil, nil)
	session.SetStatus("active")
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns", Annotations: map[string]string{sessionSuspendedAtAnnotation: time.Now().Format(time.RFC3339Nano)}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.RefreshRunnerSessionStatus(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if session.Status() != "suspended" {
		t.Fatalf("status = %q, want suspended", session.Status())
	}
}

func TestRefreshRunnerSessionStatusUsesCanonicalProvisionError(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "failed-provision-runner"
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, "agentapi-session-"+sessionID+"-svc", "", "test-ns", 9000, nil, nil)
	session.SetStatus("starting")
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.createProvisionRequest(ctx, &ProvisionRequest{
		RequestID: "request-1", SessionID: sessionID, Status: "error",
		Message: "setup failed: repository not found", ErrorCode: "setup_failed", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if err := manager.RefreshRunnerSessionStatus(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if session.Status() != "error" {
		t.Fatalf("status = %q, want error", session.Status())
	}
	if session.StatusMessage() != "setup failed: repository not found" {
		t.Fatalf("status message = %q", session.StatusMessage())
	}
	if session.ErrorCode() != "setup_failed" {
		t.Fatalf("error code = %q", session.ErrorCode())
	}
}

func TestRefreshRunnerSessionStatusCorrectsStoppedObservedFromOtherReplicaSuspend(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "suspended-by-other-replica"
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, "agentapi-session-"+sessionID+"-svc", "", "test-ns", 9000, nil, nil)
	session.SetStatus("stopped")
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns", Annotations: map[string]string{sessionSuspendedAtAnnotation: time.Now().Format(time.RFC3339Nano)}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.RefreshRunnerSessionStatus(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if session.Status() != "suspended" {
		t.Fatalf("status = %q, want suspended", session.Status())
	}
}

func TestRefreshRunnerSessionStatusDetectsNewReadyPod(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	const sessionID = "resumed-runner"
	session := NewKubernetesSession(sessionID, &entities.RunServerRequest{}, "agentapi-session-"+sessionID, "agentapi-session-"+sessionID+"-svc", "", "test-ns", 9000, nil, nil)
	session.SetStatus("stopped")
	session.SetUpdatedAt(time.Now().Add(-time.Minute))
	manager.mutex.Lock()
	manager.sessions[sessionID] = session
	manager.mutex.Unlock()
	_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod, err := manager.client.CoreV1().Pods("test-ns").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: session.DeploymentName(), Namespace: "test-ns", Labels: map[string]string{"agentapi.proxy/session-id": sessionID}, CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Minute))},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RefreshRunnerSessionStatus(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if session.Status() != "stopped" {
		t.Fatalf("status with old ready pod = %q, want stopped", session.Status())
	}
	pod.CreationTimestamp = metav1.NewTime(time.Now())
	if _, err := manager.client.CoreV1().Pods("test-ns").Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := manager.RefreshRunnerSessionStatus(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if session.Status() != "starting" {
		t.Fatalf("status = %q, want starting", session.Status())
	}
	session.SetStatus("suspended")
}

func TestPurgeStaleStockSessionsKeepsCreatingStockRegardlessOfAge(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.PodStartTimeout = 120
	ctx := context.Background()

	for _, tc := range []struct {
		id      string
		created time.Time
	}{
		{id: "expired-creating", created: time.Now().Add(-10 * time.Minute)},
		{id: "current-creating", created: time.Now()},
	} {
		labels := map[string]string{
			"app.kubernetes.io/managed-by": "agentapi-proxy",
			"agentapi.proxy/stock":         "creating",
			"agentapi.proxy/session-id":    tc.id,
		}
		name := "agentapi-session-" + tc.id
		_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-svc", Namespace: "test-ns", Labels: labels, CreationTimestamp: metav1.NewTime(tc.created)},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("create service %s: %v", tc.id, err)
		}
	}

	if err := manager.PurgeStaleStockSessions(ctx); err != nil {
		t.Fatalf("PurgeStaleStockSessions failed: %v", err)
	}
	for _, id := range []string{"expired-creating", "current-creating"} {
		if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-"+id+"-svc", metav1.GetOptions{}); err != nil {
			t.Fatalf("expected %s stock to remain, got %v", id, err)
		}
	}
}

func TestCountStockSessionsIncludesCreatingReservations(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()

	for _, tc := range []struct {
		id    string
		state string
		dind  string
	}{
		{id: "ready-plain", state: "true", dind: "false"},
		{id: "creating-plain", state: "creating", dind: "false"},
		{id: "claiming-plain", state: "claiming", dind: "false"},
		{id: "creating-dind", state: "creating", dind: "true"},
	} {
		labels := map[string]string{
			"app.kubernetes.io/managed-by":      "agentapi-proxy",
			"agentapi.proxy/stock":              tc.state,
			"agentapi.proxy/capability-sandbox": "true",
			"agentapi.proxy/capability-dind":    tc.dind,
		}
		_, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + tc.id + "-svc", Namespace: "test-ns", Labels: labels},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("create service %s: %v", tc.id, err)
		}
	}

	plain, err := manager.CountStockSessions(ctx, false)
	if err != nil {
		t.Fatalf("CountStockSessions(false): %v", err)
	}
	if plain != 2 {
		t.Fatalf("CountStockSessions(false) = %d, want 2", plain)
	}
	dind, err := manager.CountStockSessions(ctx, true)
	if err != nil {
		t.Fatalf("CountStockSessions(true): %v", err)
	}
	if dind != 1 {
		t.Fatalf("CountStockSessions(true) = %d, want 1", dind)
	}
}

func TestCountStockSessionsExcludesAllocatedDirectRunners(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/session-managers/manager-a/heartbeat" {
			t.Errorf("heartbeat path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"allocated_runner_ids":["allocated-stock"]}`))
	}))
	t.Cleanup(parent.Close)
	manager.ConfigureSessionRunnerPool(parent.URL, "manager-a", "manager-token", "test-pool")

	for _, id := range []string{"allocated-stock", "idle-stock"} {
		_, err := manager.client.CoreV1().Services("test-ns").Create(context.Background(), &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + id + "-svc", Namespace: "test-ns", Labels: map[string]string{
				"app.kubernetes.io/managed-by":      "agentapi-proxy",
				"agentapi.proxy/stock":              "true",
				"agentapi.proxy/session-id":         id,
				"agentapi.proxy/session-pool":       "test-pool",
				"agentapi.proxy/capability-sandbox": "true",
				"agentapi.proxy/capability-dind":    "false",
			}}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("create service %s: %v", id, err)
		}
	}

	count, err := manager.CountStockSessionsForPool(context.Background(), "test-pool", false)
	if err != nil {
		t.Fatalf("CountStockSessionsForPool: %v", err)
	}
	if count != 1 {
		t.Fatalf("CountStockSessionsForPool = %d, want 1", count)
	}
}

func TestLegacyStockSelectionAndCountExcludePoolRunners(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	baseLabels := map[string]string{
		"app.kubernetes.io/managed-by":      "agentapi-proxy",
		"agentapi.proxy/stock":              "true",
		"agentapi.proxy/capability-sandbox": "true",
		"agentapi.proxy/capability-dind":    "false",
	}
	for _, tc := range []struct {
		id   string
		pool string
	}{{id: "pool-stock", pool: "managed"}, {id: "legacy-stock"}} {
		labels := make(map[string]string, len(baseLabels)+2)
		for key, value := range baseLabels {
			labels[key] = value
		}
		labels["agentapi.proxy/session-id"] = tc.id
		if tc.pool != "" {
			labels["agentapi.proxy/session-pool"] = tc.pool
		}
		if _, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + tc.id + "-svc", Namespace: "test-ns", Labels: labels},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	count, err := manager.CountStockSessions(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("legacy stock count = %d, want 1", count)
	}
	stock, err := manager.findStockSession(ctx, sessionRequirements(&entities.RunServerRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if stock == nil || stock.Labels["agentapi.proxy/session-id"] != "legacy-stock" {
		t.Fatalf("selected stock = %#v, want legacy-stock", stock)
	}
}

func TestBuildEnvVarsDeduplicatesControlPlaneURL(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	session := newWorkloadTestSession()
	session.Request().Environment = map[string]string{"PROVISIONER_PROXY_URL": "https://parent.example.com"}

	env := manager.buildEnvVars(session, session.Request())
	count := 0
	for _, item := range env {
		if item.Name == "PROVISIONER_PROXY_URL" {
			count++
			if item.Value != "https://parent.example.com" {
				t.Fatalf("PROVISIONER_PROXY_URL = %q", item.Value)
			}
		}
	}
	if count != 1 {
		t.Fatalf("PROVISIONER_PROXY_URL count = %d, want 1", count)
	}
	for _, item := range env {
		if item.Name == "PROVISIONER_LOCAL_PROXY_URL" && item.Value == "https://parent.example.com" {
			t.Fatal("local provisioner URL was overridden by the pool parent URL")
		}
	}
}

func TestPurgeStockSessionsForPoolOnlyDeletesRequestedPool(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()
	for _, pool := range []string{"disabled", "enabled"} {
		id := pool + "-stock"
		labels := map[string]string{
			"app.kubernetes.io/name":         "agentapi-session",
			"app.kubernetes.io/managed-by":   "agentapi-proxy",
			"agentapi.proxy/session-id":      id,
			"agentapi.proxy/session-pool":    pool,
			"agentapi.proxy/stock":           "true",
			"agentapi.proxy/capability-dind": "false",
		}
		if _, err := manager.client.CoreV1().Services("test-ns").Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "agentapi-session-" + id + "-svc", Namespace: "test-ns", Labels: labels},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	if err := manager.PurgeStockSessionsForPool(ctx, "disabled"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-disabled-stock-svc", metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("disabled pool stock still exists: %v", err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(ctx, "agentapi-session-enabled-stock-svc", metav1.GetOptions{}); err != nil {
		t.Fatalf("enabled pool stock was deleted: %v", err)
	}
}

func TestCreateStockSessionReturnsBeforeWorkloadIsReady(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.PodStartTimeout = 1

	started := time.Now()
	if err := manager.CreateStockSession(context.Background(), false); err != nil {
		t.Fatalf("CreateStockSession: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("CreateStockSession waited %s for workload readiness", elapsed)
	}

	services, err := manager.client.CoreV1().Services("test-ns").List(context.Background(), metav1.ListOptions{
		LabelSelector: "agentapi.proxy/stock=creating",
	})
	if err != nil {
		t.Fatalf("list creating stock services: %v", err)
	}
	if len(services.Items) != 1 {
		t.Fatalf("creating stock services = %d, want 1", len(services.Items))
	}
}

func TestWaitForStockSessionWorkloadReadyHasNoStartupTimeout(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	manager.k8sConfig.PodStartTimeout = 0
	session := NewKubernetesSession(
		"slow-stock",
		&entities.RunServerRequest{},
		"agentapi-session-slow-stock",
		"agentapi-session-slow-stock-svc",
		"agentapi-session-slow-stock-pvc",
		"test-ns",
		9000,
		func() {},
		nil,
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- manager.waitForSessionWorkloadReady(ctx, session)
	}()

	select {
	case err := <-done:
		t.Fatalf("readiness wait returned before cancellation: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-done; !stderrors.Is(err, context.Canceled) {
		t.Fatalf("readiness wait error = %v, want context cancellation", err)
	}
}

func TestCleanupStockSessionResourcesUsesIndependentContext(t *testing.T) {
	manager := newWorkloadTestManager(t, false)

	session := NewKubernetesSession(
		"cleanup-stock",
		&entities.RunServerRequest{},
		"agentapi-session-cleanup-stock",
		"agentapi-session-cleanup-stock-svc",
		"agentapi-session-cleanup-stock-pvc",
		"test-ns",
		9000,
		func() {},
		nil,
	)
	_, err := manager.client.CoreV1().Services("test-ns").Create(context.Background(), &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: session.ServiceName(), Namespace: "test-ns"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create service: %v", err)
	}

	// This helper intentionally accepts no caller context, so a timeout in the
	// stock creation request cannot cancel these deletion calls.
	if err := manager.cleanupStockSessionResources(session); err != nil {
		t.Fatalf("cleanupStockSessionResources failed: %v", err)
	}
	if _, err := manager.client.CoreV1().Services("test-ns").Get(context.Background(), session.ServiceName(), metav1.GetOptions{}); !errors.IsNotFound(err) {
		t.Fatalf("expected stock service to be deleted, got %v", err)
	}
}

func TestStockPodTemplateHashTracksEffectiveSessionTemplate(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	ctx := context.Background()

	baseHash, err := manager.stockPodTemplateHash(ctx, false)
	if err != nil {
		t.Fatalf("Failed to calculate base stock template hash: %v", err)
	}
	repeatedHash, err := manager.stockPodTemplateHash(ctx, false)
	if err != nil {
		t.Fatalf("Failed to recalculate stock template hash: %v", err)
	}
	if repeatedHash != baseHash {
		t.Fatalf("Stock template hash is not stable: %q != %q", repeatedHash, baseHash)
	}

	dindHash, err := manager.stockPodTemplateHash(ctx, true)
	if err != nil {
		t.Fatalf("Failed to calculate DinD stock template hash: %v", err)
	}
	if dindHash == baseHash {
		t.Fatalf("DinD and non-DinD stock templates have the same hash %q", baseHash)
	}

	manager.k8sConfig.Image = "changed-session-image:latest"
	changedHash, err := manager.stockPodTemplateHash(ctx, false)
	if err != nil {
		t.Fatalf("Failed to calculate changed stock template hash: %v", err)
	}
	if changedHash == baseHash {
		t.Fatalf("Session image change did not alter stock template hash %q", baseHash)
	}
}

func TestBuildDeploymentConfiguresExecutorAudit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		disabled   bool
		env, value string
	}{
		{"default", false, "CCPLANT_EXECUTOR_AUDIT_SOCKET", provisionerSocketPath},
		{"disabled", true, "CCPLANT_EXECUTOR_AUDIT_DISABLED", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := newWorkloadTestManager(t, false)
			manager.k8sConfig.CLIImage = "example/cli:v1"
			manager.k8sConfig.ExecutorEnabled = true
			manager.k8sConfig.ExecutorAuditDisabled = tc.disabled
			session := newWorkloadTestSession()
			deployment, err := manager.buildDeployment(t.Context(), session, session.Request())
			if err != nil {
				t.Fatal(err)
			}
			spec := deployment.Spec.Template.Spec
			executor := findContainerByName(spec.InitContainers, "executor")
			if executor == nil || !hasEnvValue(executor.Env, tc.env, tc.value) {
				t.Fatalf("executor missing %s=%s", tc.env, tc.value)
			}
			main := findContainerByName(spec.Containers, "agentapi")
			if main == nil || !hasEnvValue(main.Env, "CCPLANT_EXECUTOR_REQUIRED", "1") {
				t.Fatal("agent container does not require the executor")
			}
		})
	}
}
