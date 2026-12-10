package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRequiresLegacySessionManagerLeaseMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("new install", func(t *testing.T) {
		migration, err := requiresLegacySessionManagerLeaseMigration(ctx, fake.NewSimpleClientset(), "sessions", "manager")
		require.NoError(t, err)
		require.False(t, migration)
	})

	t.Run("legacy deployment", func(t *testing.T) {
		client := fake.NewSimpleClientset(sessionManagerDeploymentForLeaseMigrationTest(nil))
		migration, err := requiresLegacySessionManagerLeaseMigration(ctx, client, "sessions", "manager")
		require.NoError(t, err)
		require.True(t, migration)
	})

	t.Run("already migrated", func(t *testing.T) {
		client := fake.NewSimpleClientset(sessionManagerDeploymentForLeaseMigrationTest([]corev1.EnvVar{{
			Name: "AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME", Value: "manager",
		}}))
		migration, err := requiresLegacySessionManagerLeaseMigration(ctx, client, "sessions", "manager")
		require.NoError(t, err)
		require.False(t, migration)
	})
}

func TestSessionManagerInstallPersistenceFlags(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()

	require.Equal(t, "false", command.Flags().Lookup("persistence").DefValue)
	require.Equal(t, "", command.Flags().Lookup("persistence-backend").DefValue)
	require.Equal(t, "", command.Flags().Lookup("s3-bucket").DefValue)
	require.Equal(t, "", command.Flags().Lookup("s3-region").DefValue)
	require.Equal(t, "access-key-id", command.Flags().Lookup("s3-access-key-id-secret-key").DefValue)
	require.Equal(t, "", command.Flags().Lookup("persistence-s3-bucket").DefValue)
	require.Equal(t, "", command.Flags().Lookup("persistence-s3-region").DefValue)
	require.Equal(t, "", command.Flags().Lookup("persistence-s3-prefix").DefValue)
	require.Equal(t, "access-key-id", command.Flags().Lookup("persistence-s3-access-key-id-secret-key").DefValue)
	require.Equal(t, "secret-access-key", command.Flags().Lookup("persistence-s3-secret-access-key-secret-key").DefValue)
	require.Equal(t, "", command.Flags().Lookup("storage-class").DefValue)
	require.Equal(t, "10Gi", command.Flags().Lookup("persistence-size").DefValue)
}

func TestSessionManagerInstallSessionServiceAccountFlags(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()

	require.Equal(t, "", command.Flags().Lookup("session-service-account").DefValue)
}

func TestSessionManagerInstallValuesFlag(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()

	flag := command.Flags().Lookup("file")
	require.NotNil(t, flag)
	require.Equal(t, "f", flag.Shorthand)
	require.Empty(t, command.Flags().Lookup("values").Shorthand)
}

func TestEnsureSessionServiceAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("creates missing account without RBAC", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		require.NoError(t, ensureSessionServiceAccount(ctx, client, "sessions", "builder"))

		account, err := client.CoreV1().ServiceAccounts("sessions").Get(ctx, "builder", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, "builder", account.Name)
		require.Empty(t, account.Secrets)
		require.Len(t, client.Actions(), 3)
	})

	t.Run("keeps existing account", func(t *testing.T) {
		existing := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Name: "builder", Namespace: "sessions", Annotations: map[string]string{"example.com/identity": "builder"},
		}}
		client := fake.NewSimpleClientset(existing)
		require.NoError(t, ensureSessionServiceAccount(ctx, client, "sessions", "builder"))

		account, err := client.CoreV1().ServiceAccounts("sessions").Get(ctx, "builder", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, "builder", account.Annotations["example.com/identity"])
		require.Len(t, client.Actions(), 2)
	})

	t.Run("does nothing when unset", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		require.NoError(t, ensureSessionServiceAccount(ctx, client, "sessions", ""))
		require.Empty(t, client.Actions())
	})
}

func TestSessionManagerInstallRequiresS3BackendForPersistenceS3(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()
	command.SetArgs([]string{
		"--upstream", "https://ccplant.example.com",
		"--persistence-s3-bucket", "workspaces",
	})

	err := command.ExecuteContext(context.Background())
	require.ErrorContains(t, err, "--persistence-s3-bucket requires --persistence-backend=s3")
}

func TestSessionManagerInstallRequiresBucketForSharedS3(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()
	command.SetArgs([]string{
		"--upstream", "https://ccplant.example.com",
		"--s3-region", "us-east-1",
	})

	err := command.ExecuteContext(context.Background())
	require.ErrorContains(t, err, "--s3-bucket is required")
}

func TestSessionManagerInstallRejectsInvalidPersistenceBackend(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()
	command.SetArgs([]string{
		"--upstream", "https://ccplant.example.com",
		"--persistence-backend", "unsupported",
	})

	err := command.ExecuteContext(context.Background())
	require.ErrorContains(t, err, "--persistence-backend must be volume, s3, or empty")
}

func TestSessionManagerInstallRejectsInvalidPersistenceSize(t *testing.T) {
	t.Parallel()
	command := newSessionManagerInstallCommand()
	command.SetArgs([]string{
		"--upstream", "https://ccplant.example.com",
		"--persistence",
		"--persistence-size", "invalid",
	})

	err := command.ExecuteContext(context.Background())
	require.ErrorContains(t, err, "--persistence-size must be a positive Kubernetes resource quantity")
}

func TestSessionManagerInstallSecretsOnlyCreatesOnlySecrets(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/session-managers/enroll":
			_, _ = w.Write([]byte(`{"id":"manager-1","connection_token":"connection-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/internal/session-managers/manager-1/runtime-profile":
			require.Equal(t, "Bearer connection-1", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := fake.NewSimpleClientset()
	runner := &recordingInstallCommandRunner{}
	var stdout strings.Builder
	opts := sessionManagerInstallOptions{
		upstream:              server.URL,
		registrationToken:     "registration-1",
		namespace:             "gitops-managed",
		release:               "manager",
		pool:                  "builders",
		instanceID:            "gitops-managed/manager",
		connectionSecret:      "manager-parent",
		internalSecret:        "manager-internal",
		provisionerSecret:     "manager-provisioner",
		sessionServiceAccount: "gitops-service-account",
		createNamespace:       true,
		secretsOnly:           true,
	}

	err := runSessionManagerInstallWithClient(context.Background(), &stdout, io.Discard, opts, runner, client)
	require.NoError(t, err)
	require.Empty(t, runner.name)
	require.Empty(t, runner.args)
	require.Contains(t, stdout.String(), "Session manager Secrets reconciled in namespace gitops-managed (manager manager-1)")

	secrets, err := client.CoreV1().Secrets("gitops-managed").List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, secrets.Items, 3)
	require.ElementsMatch(t, []string{"manager-parent", "manager-internal", "manager-provisioner"}, []string{
		secrets.Items[0].Name, secrets.Items[1].Name, secrets.Items[2].Name,
	})
	_, err = client.CoreV1().Namespaces().Get(context.Background(), "gitops-managed", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err))
	_, err = client.CoreV1().ServiceAccounts("gitops-managed").Get(context.Background(), "gitops-service-account", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err))
}

func TestSessionManagerInstallValuesIncludesSessionPVC(t *testing.T) {
	t.Parallel()
	opts := sessionManagerInstallOptions{
		upstream:                        "https://ccplant.example.com",
		release:                         "manager",
		pool:                            "builders",
		connectionSecret:                "manager-parent",
		internalSecret:                  "manager-internal",
		provisionerSecret:               "manager-provisioner",
		sessionServiceAccount:           "builder-session",
		persistence:                     true,
		persistenceBackend:              "volume",
		s3Bucket:                        "global-workspaces",
		s3Region:                        "eu-west-1",
		s3AccessKeySecret:               "global-s3",
		s3AccessKeySecretKey:            "access-key-id",
		s3SecretKeySecret:               "global-s3",
		s3SecretKeySecretKey:            "secret-access-key",
		persistenceS3Bucket:             "workspaces",
		persistenceS3Region:             "us-east-1",
		persistenceS3Prefix:             "snapshots/",
		persistenceS3Endpoint:           "https://s3.example.com",
		persistenceS3AccessKeySecret:    "workspace-s3",
		persistenceS3AccessKeySecretKey: "access-key-id",
		persistenceS3SecretKeySecret:    "workspace-s3",
		persistenceS3SecretKeySecretKey: "secret-access-key",
		storageClass:                    "fast",
		persistenceSize:                 "20Gi",
	}

	values := sessionManagerInstallValues(opts, &installedManagerCredentials{ManagerID: "manager-1"}, false)
	session := values["session"].(map[string]any)
	require.Equal(t, "builder-session", session["serviceAccountName"])
	require.Equal(t, map[string]any{"disableServiceAccountToken": false}, session["isolation"])
	pvc := session["pvc"].(map[string]any)
	require.Equal(t, true, pvc["enabled"])
	require.Equal(t, "fast", pvc["storageClass"])
	require.Equal(t, "20Gi", pvc["storageSize"])
	persistence := values["sessionPersistence"].(map[string]any)
	require.Equal(t, true, persistence["enabled"])
	require.Equal(t, "volume", persistence["backend"])
	s3 := persistence["s3"].(map[string]any)
	require.Equal(t, "workspaces", s3["bucket"])
	require.Equal(t, "us-east-1", s3["region"])
	require.Equal(t, "snapshots/", s3["prefix"])
	require.Equal(t, "https://s3.example.com", s3["endpoint"])
	require.Equal(t, map[string]any{"name": "workspace-s3", "key": "access-key-id"}, s3["accessKeyIdSecretRef"])
	require.Equal(t, map[string]any{"name": "workspace-s3", "key": "secret-access-key"}, s3["secretAccessKeySecretRef"])
	globalS3 := values["s3"].(map[string]any)
	require.Equal(t, "global-workspaces", globalS3["bucket"])
	require.Equal(t, "eu-west-1", globalS3["region"])
	require.Equal(t, map[string]any{"name": "global-s3", "key": "access-key-id"}, globalS3["accessKeyIdSecretRef"])
}

func TestSessionManagerInstallValuesDoesNotMountServiceAccountTokenByDefault(t *testing.T) {
	t.Parallel()
	values := sessionManagerInstallValues(sessionManagerInstallOptions{}, &installedManagerCredentials{}, false)

	session := values["session"].(map[string]any)
	require.Equal(t, "", session["serviceAccountName"])
	require.Equal(t, map[string]any{"disableServiceAccountToken": true}, session["isolation"])
}

func TestSessionManagerInstallValuesEnablesWorkspaceWithoutPersistence(t *testing.T) {
	t.Parallel()
	values := sessionManagerInstallValues(sessionManagerInstallOptions{
		workspace:       true,
		s3Bucket:        "shared-workspaces",
		s3Region:        "ap-northeast-1",
		persistenceSize: "10Gi",
	}, &installedManagerCredentials{}, false)

	workspace := values["workspace"].(map[string]any)
	require.Equal(t, true, workspace["enabled"])
	persistence := values["sessionPersistence"].(map[string]any)
	require.Equal(t, false, persistence["enabled"])
	require.Equal(t, "", persistence["backend"])
	require.Equal(t, "shared-workspaces", values["s3"].(map[string]any)["bucket"])
}

func TestAPIBaseURLDoesNotAddAPath(t *testing.T) {
	t.Parallel()

	require.Equal(t, "https://ccplant.example.com", apiBaseURL("https://ccplant.example.com/"))
	require.Equal(t, "https://ccplant.example.com/custom/api", apiBaseURL("https://ccplant.example.com/custom/api/"))
}

func TestSessionManagerHelmUpgradeArgsForceServerSideApplyConflicts(t *testing.T) {
	t.Parallel()
	opts := sessionManagerInstallOptions{
		release:         "manager",
		chart:           "oci://example.com/session-manager",
		namespace:       "sessions",
		timeout:         "10m",
		createNamespace: true,
		wait:            true,
		version:         "v1.2.3",
		valuesFiles:     []string{"base.yaml", "scheduling.yaml"},
	}

	args := sessionManagerHelmUpgradeArgs(opts, "/tmp/values.yaml", false)

	require.Equal(t, []string{
		"upgrade", "--install", "manager", "oci://example.com/session-manager",
		"--namespace", "sessions",
		"--values", "base.yaml",
		"--values", "scheduling.yaml",
		"--values", "/tmp/values.yaml",
		"--timeout", "10m",
		"--force-conflicts",
		"--create-namespace",
		"--wait",
		"--version", "v1.2.3",
	}, args)
}

func TestSessionManagerHelmUpgradeArgsUsesCLIVersionByDefault(t *testing.T) {
	previous := buildinfo.Version
	buildinfo.Version = "v1.4.2"
	t.Cleanup(func() { buildinfo.Version = previous })

	opts := sessionManagerInstallOptions{
		release:   "manager",
		chart:     "oci://example.com/session-manager",
		namespace: "sessions",
		timeout:   "10m",
	}

	args := sessionManagerHelmUpgradeArgs(opts, "/tmp/values.yaml", false)

	require.Equal(t, []string{"--version", "v1.4.2"}, args[len(args)-2:])
}

func sessionManagerDeploymentForLeaseMigrationTest(env []corev1.EnvVar) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "manager", Namespace: "sessions"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "session-manager", Env: env,
		}}}}},
	}
}

func TestEnsureManagerCredentialsEnrollsAndPersistsSecret(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/session-managers/enroll", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"manager-1","connection_token":"connection-1"}`))
	}))
	defer server.Close()

	client := fake.NewSimpleClientset()
	opts := sessionManagerInstallOptions{upstream: server.URL, registrationToken: "registration-1", namespace: "sessions", release: "manager", instanceID: "sessions/manager", connectionSecret: "manager-parent"}
	result, err := ensureManagerCredentials(context.Background(), client, opts)
	require.NoError(t, err)
	require.Equal(t, "manager-1", result.ManagerID)
	secret, err := client.CoreV1().Secrets("sessions").Get(context.Background(), "manager-parent", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "manager-1", string(secret.Data["manager-id"]))
	require.Equal(t, "connection-1", string(secret.Data["connection-token"]))
	require.Equal(t, "sessions/manager", string(secret.Data["instance-id"]))
	require.Equal(t, server.URL, string(secret.Data["upstream-url"]))
	require.Equal(t, "keep", secret.Annotations["helm.sh/resource-policy"])
}

func TestEnsureManagerCredentialsReusesSecretOnUpgrade(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "manager-parent", Namespace: "sessions"}, Data: map[string][]byte{
		"manager-id": []byte("manager-1"), "connection-token": []byte("connection-1"),
	}})
	opts := sessionManagerInstallOptions{namespace: "sessions", connectionSecret: "manager-parent"}
	result, err := ensureManagerCredentials(context.Background(), client, opts)
	require.NoError(t, err)
	require.Equal(t, "manager-1", result.ManagerID)

}

func TestEnsureManagerCredentialsKeepsManagerIDAcrossRepeatedInstalls(t *testing.T) {
	t.Parallel()
	var enrollments atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/session-managers/enroll":
			enrollments.Add(1)
			_, _ = w.Write([]byte(`{"id":"manager-1","connection_token":"connection-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/internal/session-managers/manager-1/runtime-profile":
			require.Equal(t, "Bearer connection-1", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"revision":"test"}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := fake.NewSimpleClientset()
	initial := sessionManagerInstallOptions{
		upstream:          server.URL,
		registrationToken: "registration-1",
		namespace:         "sessions",
		release:           "manager",
		pool:              "dev",
		instanceID:        "sessions/manager",
		connectionSecret:  "manager-parent",
	}
	installed, err := ensureManagerCredentials(context.Background(), client, initial)
	require.NoError(t, err)

	upgrade := initial
	upgrade.registrationToken = ""
	updated, err := ensureManagerCredentials(context.Background(), client, upgrade)
	require.NoError(t, err)
	require.Equal(t, installed.ManagerID, updated.ManagerID)
	require.Equal(t, installed.ConnectionToken, updated.ConnectionToken)
	require.Equal(t, int32(1), enrollments.Load())
}

func TestEnsureManagerCredentialsRejectsRegistrationTokenWhenSecretExists(t *testing.T) {
	t.Parallel()
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "manager-parent", Namespace: "sessions"}, Data: map[string][]byte{
		"manager-id": []byte("manager-1"), "connection-token": []byte("connection-1"),
	}})
	opts := sessionManagerInstallOptions{
		registrationToken: "registration-2",
		namespace:         "sessions",
		connectionSecret:  "manager-parent",
	}

	_, err := ensureManagerCredentials(context.Background(), client, opts)
	require.ErrorContains(t, err, "--registration-token is only valid for the initial install")

	secret, getErr := client.CoreV1().Secrets("sessions").Get(context.Background(), "manager-parent", metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Equal(t, "manager-1", string(secret.Data["manager-id"]))
	require.Equal(t, "connection-1", string(secret.Data["connection-token"]))
}

func TestEnsureManagerCredentialsRequiresRegistrationTokenInitially(t *testing.T) {
	t.Parallel()
	_, err := ensureManagerCredentials(context.Background(), fake.NewSimpleClientset(), sessionManagerInstallOptions{namespace: "sessions", connectionSecret: "manager-parent"})
	require.ErrorContains(t, err, "registration-token is required")
}

func TestEnsureManagerCredentialsIssuesTokenAndEnrolls(t *testing.T) {
	t.Setenv("INSTALL_TEST_API_KEY", "api-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session-managers/enroll" {
			require.Equal(t, "api-key", r.Header.Get("X-API-Key"))
		}
		switch r.URL.Path {
		case "/session-managers":
			_, _ = w.Write([]byte(`{"session_managers":[]}`))
		case "/session-managers/registration-tokens":
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.NotContains(t, payload, "pool")
			require.NotContains(t, payload, "default")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"registration_token":"registration-1"}`))
		case "/session-managers/enroll":
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.NotContains(t, payload, "pool")
			require.NotContains(t, payload, "default")
			_, _ = w.Write([]byte(`{"id":"manager-1","connection_token":"connection-1"}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	opts := sessionManagerInstallOptions{upstream: server.URL, apiKeyEnv: "INSTALL_TEST_API_KEY", scope: "user", name: "manager", pool: "dev", namespace: "sessions", release: "manager", instanceID: "sessions/manager", connectionSecret: "manager-parent"}
	result, err := ensureManagerCredentials(context.Background(), fake.NewSimpleClientset(), opts)
	require.NoError(t, err)
	require.Equal(t, "manager-1", result.ManagerID)
}

func TestEnsureManagerCredentialsReenrollsRejectedSecret(t *testing.T) {
	t.Setenv("INSTALL_TEST_API_KEY", "api-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/runtime-profile"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"invalid manager token"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/session-managers":
			_, _ = w.Write([]byte(`{"session_managers":[{"id":"manager-1","name":"manager","install_pool":"dev","labels":{"namespace":"sessions","release":"manager"}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/session-managers/manager-1/registration-token":
			_, _ = w.Write([]byte(`{"registration_token":"registration-2"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/session-managers/enroll":
			_, _ = w.Write([]byte(`{"id":"manager-1","connection_token":"connection-2"}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "manager-parent", Namespace: "sessions"}, Data: map[string][]byte{
		"manager-id": []byte("manager-1"), "connection-token": []byte("connection-1"), "pool": []byte("dev"), "upstream-url": []byte(apiBaseURL(server.URL)),
	}})
	opts := sessionManagerInstallOptions{upstream: server.URL, apiKeyEnv: "INSTALL_TEST_API_KEY", scope: "user", name: "manager", pool: "dev", namespace: "sessions", release: "manager", instanceID: "sessions/manager", connectionSecret: "manager-parent"}
	result, err := ensureManagerCredentials(context.Background(), client, opts)
	require.NoError(t, err)
	require.Equal(t, "connection-2", result.ConnectionToken)
	secret, err := client.CoreV1().Secrets("sessions").Get(context.Background(), "manager-parent", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "connection-2", string(secret.Data["connection-token"]))
}
