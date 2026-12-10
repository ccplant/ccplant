package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/yaml"
)

type sessionManagerInstallOptions struct {
	manifest                                                       string
	targetType, upstream, registrationToken, registrationTokenFile string
	apiKeyEnv, apiKeyFile, scope, teamID                           string
	namespace, release, chart, version, pool, name, instanceID     string
	valuesFiles                                                    []string
	connectionSecret, internalSecret, provisionerSecret            string
	sessionServiceAccount                                          string
	storageClass, persistenceSize, persistenceBackend              string
	s3Bucket, s3Region, s3Prefix, s3Endpoint                       string
	s3AccessKeySecret, s3AccessKeySecretKey                        string
	s3SecretKeySecret, s3SecretKeySecretKey                        string
	persistenceS3Bucket, persistenceS3Region, persistenceS3Prefix  string
	persistenceS3Endpoint                                          string
	persistenceS3AccessKeySecret, persistenceS3AccessKeySecretKey  string
	persistenceS3SecretKeySecret, persistenceS3SecretKeySecretKey  string
	workspaceS3Bucket, workspaceS3Region, workspaceS3Prefix        string
	workspaceS3Endpoint                                            string
	workspaceS3AccessKeySecret, workspaceS3AccessKeySecretKey      string
	workspaceS3SecretKeySecret, workspaceS3SecretKeySecretKey      string
	createNamespace, wait, secretsOnly                             bool
	persistence, workspace                                         bool
	timeout                                                        string
	valueOverrides                                                 map[string]any
}

type installedManagerCredentials struct {
	ManagerID, ConnectionToken string
}

func newSessionManagerInstallCommand() *cobra.Command {
	var opts sessionManagerInstallOptions
	command := &cobra.Command{
		Use:   "install",
		Short: "Install and enroll a session manager",
		Args:  cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if opts.manifest == "" {
				return nil
			}
			return loadSessionManagerInstallManifest(opts.manifest, cmd.Flags(), &opts)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSessionManagerInstall(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), opts, execInstallCommandRunner{})
		},
	}
	flags := command.Flags()
	flags.StringVarP(&opts.manifest, "file", "f", "", "SessionManager manifest file")
	flags.StringVar(&opts.targetType, "type", "kubernetes", "installation type (kubernetes)")
	flags.StringVar(&opts.upstream, "upstream", "", "parent API base URL (for example https://dev.ccplant.com/api/v1)")
	flags.StringVar(&opts.registrationToken, "registration-token", "", "one-time registration token (initial install only)")
	flags.StringVar(&opts.registrationTokenFile, "registration-token-file", "", "file containing a one-time registration token")
	flags.StringVar(&opts.apiKeyEnv, "api-key-env", "AGENTAPI_KEY", "environment variable containing the parent API key")
	flags.StringVar(&opts.apiKeyFile, "api-key-file", "", "file containing the parent API key")
	flags.StringVar(&opts.scope, "scope", "user", "manager ownership scope (user or team)")
	flags.StringVar(&opts.teamID, "team-id", "", "manager owner team when --scope=team")
	flags.StringVarP(&opts.namespace, "namespace", "n", "ccplant-session", "Kubernetes namespace")
	flags.StringVar(&opts.release, "release", "session-manager", "Helm release name")
	flags.StringVar(&opts.chart, "chart", "oci://ghcr.io/ccplant/charts/session-manager", "session-manager Helm chart")
	flags.StringVar(&opts.version, "version", "", "Helm chart version (defaults to the ccplant CLI version)")
	flags.StringArrayVar(&opts.valuesFiles, "values", nil, "additional Helm values file (can be specified multiple times)")
	flags.StringVar(&opts.pool, "pool", "default", "logical pool supplied by this manager")
	flags.StringVar(&opts.name, "name", "", "manager display name")
	flags.StringVar(&opts.instanceID, "instance-id", "", "stable manager instance ID")
	flags.StringVar(&opts.connectionSecret, "connection-secret", "", "Secret holding manager credentials")
	flags.StringVar(&opts.internalSecret, "internal-secret", "", "Secret holding the internal API token")
	flags.StringVar(&opts.provisionerSecret, "provisioner-secret", "", "Secret holding the provisioner token")
	flags.StringVar(&opts.sessionServiceAccount, "session-service-account", "", "ServiceAccount mounted in session Pods (disabled when empty)")
	flags.BoolVar(&opts.persistence, "persistence", false, "enable a PersistentVolumeClaim for each session workspace")
	flags.StringVar(&opts.persistenceBackend, "persistence-backend", "", "session state persistence backend (volume or s3)")
	flags.StringVar(&opts.s3Bucket, "s3-bucket", "", "shared S3 bucket for Session Manager features")
	flags.StringVar(&opts.s3Region, "s3-region", "", "AWS region for the shared S3 service")
	flags.StringVar(&opts.s3Prefix, "s3-prefix", "", "shared S3 key prefix")
	flags.StringVar(&opts.s3Endpoint, "s3-endpoint", "", "custom shared S3-compatible endpoint")
	flags.StringVar(&opts.s3AccessKeySecret, "s3-access-key-id-secret", "", "Secret containing the shared S3 access key ID (omit for workload identity)")
	flags.StringVar(&opts.s3AccessKeySecretKey, "s3-access-key-id-secret-key", "access-key-id", "key in the shared S3 access key ID Secret")
	flags.StringVar(&opts.s3SecretKeySecret, "s3-secret-access-key-secret", "", "Secret containing the shared S3 secret access key (omit for workload identity)")
	flags.StringVar(&opts.s3SecretKeySecretKey, "s3-secret-access-key-secret-key", "secret-access-key", "key in the shared S3 secret access key Secret")
	flags.StringVar(&opts.persistenceS3Bucket, "persistence-s3-bucket", "", "S3 bucket for ordinary session checkpoints")
	flags.StringVar(&opts.persistenceS3Region, "persistence-s3-region", "", "S3 region for ordinary session checkpoints")
	flags.StringVar(&opts.persistenceS3Prefix, "persistence-s3-prefix", "", "S3 key prefix for ordinary session checkpoints")
	flags.StringVar(&opts.persistenceS3Endpoint, "persistence-s3-endpoint", "", "custom S3-compatible endpoint")
	flags.StringVar(&opts.persistenceS3AccessKeySecret, "persistence-s3-access-key-id-secret", "", "Secret containing the S3 access key ID")
	flags.StringVar(&opts.persistenceS3AccessKeySecretKey, "persistence-s3-access-key-id-secret-key", "access-key-id", "key in the S3 access key ID Secret")
	flags.StringVar(&opts.persistenceS3SecretKeySecret, "persistence-s3-secret-access-key-secret", "", "Secret containing the S3 secret access key")
	flags.StringVar(&opts.persistenceS3SecretKeySecretKey, "persistence-s3-secret-access-key-secret-key", "secret-access-key", "key in the S3 secret access key Secret")
	flags.BoolVar(&opts.workspace, "workspace", false, "enable reusable Workspace snapshots")
	flags.StringVar(&opts.workspaceS3Bucket, "workspace-s3-bucket", "", "dedicated S3 bucket for Workspace snapshots")
	flags.StringVar(&opts.workspaceS3Region, "workspace-s3-region", "", "AWS region for the dedicated Workspace S3 service")
	flags.StringVar(&opts.workspaceS3Prefix, "workspace-s3-prefix", "", "S3 key prefix for Workspace snapshots")
	flags.StringVar(&opts.workspaceS3Endpoint, "workspace-s3-endpoint", "", "custom Workspace S3-compatible endpoint")
	flags.StringVar(&opts.workspaceS3AccessKeySecret, "workspace-s3-access-key-id-secret", "", "Secret containing the Workspace S3 access key ID")
	flags.StringVar(&opts.workspaceS3AccessKeySecretKey, "workspace-s3-access-key-id-secret-key", "access-key-id", "key in the Workspace S3 access key ID Secret")
	flags.StringVar(&opts.workspaceS3SecretKeySecret, "workspace-s3-secret-access-key-secret", "", "Secret containing the Workspace S3 secret access key")
	flags.StringVar(&opts.workspaceS3SecretKeySecretKey, "workspace-s3-secret-access-key-secret-key", "secret-access-key", "key in the Workspace S3 secret access key Secret")
	flags.StringVar(&opts.storageClass, "storage-class", "", "StorageClass for session workspace PVCs (uses the cluster default when empty)")
	flags.StringVar(&opts.persistenceSize, "persistence-size", "10Gi", "size of each session workspace PVC")
	flags.BoolVar(&opts.createNamespace, "create-namespace", true, "create the namespace if missing")
	flags.BoolVar(&opts.wait, "wait", true, "wait for Helm resources to become ready")
	flags.BoolVar(&opts.secretsOnly, "secrets-only", false, "create or reconcile only the Session Manager Secrets (all other resources are managed externally)")
	flags.StringVar(&opts.timeout, "timeout", "10m", "Helm operation timeout")
	return command
}

func runSessionManagerInstall(ctx context.Context, stdout, stderr io.Writer, opts sessionManagerInstallOptions, runner installCommandRunner) error {
	if strings.TrimSpace(opts.upstream) == "" {
		return errors.New("--upstream or spec.upstream in the -f manifest is required")
	}
	if opts.targetType != "kubernetes" {
		return fmt.Errorf("unsupported session manager type %q", opts.targetType)
	}
	if opts.registrationToken != "" && opts.registrationTokenFile != "" {
		return errors.New("use only one of --registration-token and --registration-token-file")
	}
	if opts.scope != "user" && opts.scope != "team" {
		return errors.New("--scope must be user or team")
	}
	if opts.scope == "team" && strings.TrimSpace(opts.teamID) == "" {
		return errors.New("--team-id is required when --scope=team")
	}
	if opts.persistenceBackend != "" && opts.persistenceBackend != "volume" && opts.persistenceBackend != "s3" {
		return errors.New("--persistence-backend must be volume, s3, or empty")
	}
	if opts.persistenceS3Bucket != "" && opts.persistenceBackend != "s3" {
		return errors.New("--persistence-s3-bucket requires --persistence-backend=s3")
	}
	if (opts.persistenceS3AccessKeySecret == "") != (opts.persistenceS3SecretKeySecret == "") {
		return errors.New("--persistence-s3-access-key-id-secret and --persistence-s3-secret-access-key-secret must be configured together")
	}
	if opts.persistenceS3Bucket == "" && (opts.persistenceS3Region != "" || opts.persistenceS3Prefix != "" || opts.persistenceS3Endpoint != "" || opts.persistenceS3AccessKeySecret != "") {
		return errors.New("--persistence-s3-bucket is required when another persistence S3 option is configured")
	}
	if opts.persistenceBackend == "s3" && opts.persistenceS3Bucket == "" && opts.s3Bucket == "" {
		return errors.New("--persistence-backend=s3 requires --s3-bucket or --persistence-s3-bucket")
	}
	if (opts.s3AccessKeySecret == "") != (opts.s3SecretKeySecret == "") {
		return errors.New("--s3-access-key-id-secret and --s3-secret-access-key-secret must be configured together")
	}
	if opts.s3Bucket == "" && (opts.s3Region != "" || opts.s3Prefix != "" || opts.s3Endpoint != "" || opts.s3AccessKeySecret != "") {
		return errors.New("--s3-bucket is required when another shared S3 option is configured")
	}
	if (opts.workspaceS3AccessKeySecret == "") != (opts.workspaceS3SecretKeySecret == "") {
		return errors.New("--workspace-s3-access-key-id-secret and --workspace-s3-secret-access-key-secret must be configured together")
	}
	if opts.workspaceS3Bucket == "" && (opts.workspaceS3Region != "" || opts.workspaceS3Prefix != "" || opts.workspaceS3Endpoint != "" || opts.workspaceS3AccessKeySecret != "") {
		return errors.New("--workspace-s3-bucket is required when another Workspace S3 option is configured")
	}
	if opts.workspace && opts.workspaceS3Bucket == "" && opts.s3Bucket == "" {
		return errors.New("--workspace requires --s3-bucket or --workspace-s3-bucket")
	}
	if opts.persistence || opts.persistenceBackend == "volume" {
		quantity, err := resource.ParseQuantity(opts.persistenceSize)
		if err != nil || quantity.Sign() <= 0 {
			return fmt.Errorf("--persistence-size must be a positive Kubernetes resource quantity")
		}
	}
	if opts.registrationTokenFile != "" {
		data, err := os.ReadFile(opts.registrationTokenFile)
		if err != nil {
			return err
		}
		opts.registrationToken = strings.TrimSpace(string(data))
	}
	if opts.name == "" {
		opts.name = opts.release
	}
	if opts.instanceID == "" {
		opts.instanceID = opts.namespace + "/" + opts.release
	}
	if opts.connectionSecret == "" {
		opts.connectionSecret = opts.release + "-parent"
	}
	if opts.internalSecret == "" {
		opts.internalSecret = opts.release + "-internal"
	}
	if opts.provisionerSecret == "" {
		opts.provisionerSecret = opts.release + "-provisioner"
	}

	restConfig, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("load Kubernetes config: %w", err)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}
	return runSessionManagerInstallWithClient(ctx, stdout, stderr, opts, runner, client)
}

func runSessionManagerInstallWithClient(ctx context.Context, stdout, stderr io.Writer, opts sessionManagerInstallOptions, runner installCommandRunner, client kubernetes.Interface) error {
	if opts.createNamespace && !opts.secretsOnly {
		var err error
		_, err = client.CoreV1().Namespaces().Get(ctx, opts.namespace, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: opts.namespace}}, metav1.CreateOptions{})
		}
		if err != nil {
			return fmt.Errorf("ensure namespace: %w", err)
		}
	}
	if !opts.secretsOnly {
		if err := ensureSessionServiceAccount(ctx, client, opts.namespace, opts.sessionServiceAccount); err != nil {
			return err
		}
	}
	credentials, err := ensureManagerCredentials(ctx, client, opts)
	if err != nil {
		return err
	}
	if err = ensureOpaqueSecret(ctx, client, opts.namespace, opts.internalSecret, "token"); err != nil {
		return err
	}
	if err = ensureOpaqueSecret(ctx, client, opts.namespace, opts.provisionerSecret, "provisioner-token"); err != nil {
		return err
	}
	if opts.secretsOnly {
		if err = verifyManagerCredential(ctx, opts.upstream, credentials); err != nil {
			return fmt.Errorf("verify installed manager credentials: %w", err)
		}
		_, err = fmt.Fprintf(stdout, "Session manager Secrets reconciled in namespace %s (manager %s)\n", opts.namespace, credentials.ManagerID)
		return err
	}
	legacyLeaseMigration, err := requiresLegacySessionManagerLeaseMigration(ctx, client, opts.namespace, opts.release)
	if err != nil {
		return err
	}

	values := mergeSessionManagerValues(opts.valueOverrides, sessionManagerInstallValues(opts, credentials, legacyLeaseMigration))
	data, err := yaml.Marshal(values)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "ccplant-session-manager-values-*.yaml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) //nolint:errcheck
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	args := sessionManagerHelmUpgradeArgs(opts, tmpName, legacyLeaseMigration)
	if legacyLeaseMigration {
		_, _ = fmt.Fprintf(stdout, "Migrating session manager %s from the legacy shared Lease\n", opts.release)
	}
	if err = runner.Run(ctx, stdout, stderr, "helm", args...); err != nil {
		return fmt.Errorf("helm upgrade --install: %w", err)
	}
	if err = verifyManagerCredential(ctx, opts.upstream, credentials); err != nil {
		return fmt.Errorf("verify installed manager credentials: %w", err)
	}
	if _, err = fmt.Fprintf(stdout, "Session manager %s installed in namespace %s (manager %s)\n", opts.release, opts.namespace, credentials.ManagerID); err != nil {
		return err
	}
	return nil
}

// mergeSessionManagerValues overlays installer-owned values onto user overrides.
// Nested maps are merged so valueOverrides can customize chart settings without
// replacing sibling installer-managed connection settings.
func mergeSessionManagerValues(overrides, managed map[string]any) map[string]any {
	result := make(map[string]any, len(overrides)+len(managed))
	for key, value := range overrides {
		result[key] = value
	}
	for key, value := range managed {
		managedMap, managedOK := value.(map[string]any)
		existingMap, existingOK := result[key].(map[string]any)
		if managedOK && existingOK {
			result[key] = mergeSessionManagerValues(existingMap, managedMap)
			continue
		}
		result[key] = value
	}
	return result
}

func ensureSessionServiceAccount(ctx context.Context, client kubernetes.Interface, namespace, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}

	serviceAccounts := client.CoreV1().ServiceAccounts(namespace)
	if _, err := serviceAccounts.Get(ctx, name, metav1.GetOptions{}); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get session ServiceAccount %s/%s: %w", namespace, name, err)
	}
	if _, err := serviceAccounts.Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create session ServiceAccount %s/%s: %w", namespace, name, err)
	}
	return nil
}

func sessionManagerHelmUpgradeArgs(opts sessionManagerInstallOptions, valuesFile string, legacyLeaseMigration bool) []string {
	args := []string{
		"upgrade", "--install", opts.release, opts.chart,
		"--namespace", opts.namespace,
	}
	for _, file := range opts.valuesFiles {
		args = append(args, "--values", file)
	}
	args = append(args,
		// Installer-managed connection and credential values must take precedence
		// over user values files, so the generated file is deliberately last.
		"--values", valuesFile,
		"--timeout", opts.timeout,
		// The chart owns the session-manager Deployment, including its image.
		// Take over chart-managed fields if an earlier Helm invocation or another
		// ccplant release owns them through server-side apply.
		"--force-conflicts",
	)
	if opts.createNamespace {
		args = append(args, "--create-namespace")
	}
	if opts.wait {
		args = append(args, "--wait")
	}
	if legacyLeaseMigration {
		// Recreate prevents old and new Pods from leading concurrently with
		// different Lease names. Atomic rollback restores the old ReplicaSet if
		// the first migration upgrade cannot become ready.
		args = append(args, "--atomic")
	}
	version := opts.version
	if version == "" {
		version = buildinfo.Version
	}
	args = append(args, "--version", version)
	return args
}

func sessionManagerInstallValues(opts sessionManagerInstallOptions, credentials *installedManagerCredentials, legacyLeaseMigration bool) map[string]any {
	sessionServiceAccount := strings.TrimSpace(opts.sessionServiceAccount)
	sessionPersistence := map[string]any{"enabled": opts.persistenceBackend != "", "backend": opts.persistenceBackend}
	if opts.persistenceS3Bucket != "" {
		sessionPersistence["s3"] = map[string]any{
			"bucket":   opts.persistenceS3Bucket,
			"region":   opts.persistenceS3Region,
			"prefix":   opts.persistenceS3Prefix,
			"endpoint": opts.persistenceS3Endpoint,
			"accessKeyIdSecretRef": map[string]any{
				"name": opts.persistenceS3AccessKeySecret,
				"key":  opts.persistenceS3AccessKeySecretKey,
			},
			"secretAccessKeySecretRef": map[string]any{
				"name": opts.persistenceS3SecretKeySecret,
				"key":  opts.persistenceS3SecretKeySecretKey,
			},
		}
	}
	values := map[string]any{
		"fullnameOverride": opts.release,
		"parent": map[string]any{"url": apiBaseURL(opts.upstream),
			"connectionTokenSecretRef": map[string]any{"name": opts.connectionSecret, "key": "connection-token"},
			"hmacSecretRef":            map[string]any{"name": opts.connectionSecret, "key": "hmac-secret"}},
		"runner":      map[string]any{"managerId": credentials.ManagerID, "pool": opts.pool},
		"internalApi": map[string]any{"tokenSecretRef": map[string]any{"name": opts.internalSecret, "key": "token"}},
		"session": map[string]any{
			"serviceAccountName": sessionServiceAccount,
			"isolation": map[string]any{
				"disableServiceAccountToken": sessionServiceAccount == "",
			},
			"pvc": map[string]any{
				"enabled":      opts.persistence || opts.persistenceBackend == "volume",
				"storageClass": opts.storageClass,
				"storageSize":  opts.persistenceSize,
			},
			"provisioner": map[string]any{"tokenSecretRef": map[string]any{"name": opts.provisionerSecret, "key": "provisioner-token"}},
		},
		"sessionPersistence": sessionPersistence,
		"workspace":          map[string]any{"enabled": opts.workspace},
		"leaderElection": map[string]any{
			"migrateLegacyLease": legacyLeaseMigration,
		},
	}
	if opts.s3Bucket != "" {
		values["s3"] = map[string]any{
			"bucket": opts.s3Bucket, "region": opts.s3Region, "prefix": opts.s3Prefix, "endpoint": opts.s3Endpoint,
			"accessKeyIdSecretRef":     map[string]any{"name": opts.s3AccessKeySecret, "key": opts.s3AccessKeySecretKey},
			"secretAccessKeySecretRef": map[string]any{"name": opts.s3SecretKeySecret, "key": opts.s3SecretKeySecretKey},
		}
	}
	if opts.workspaceS3Bucket != "" {
		values["workspace"].(map[string]any)["s3"] = map[string]any{
			"bucket": opts.workspaceS3Bucket, "region": opts.workspaceS3Region, "prefix": opts.workspaceS3Prefix, "endpoint": opts.workspaceS3Endpoint,
			"accessKeyIdSecretRef":     map[string]any{"name": opts.workspaceS3AccessKeySecret, "key": opts.workspaceS3AccessKeySecretKey},
			"secretAccessKeySecretRef": map[string]any{"name": opts.workspaceS3SecretKeySecret, "key": opts.workspaceS3SecretKeySecretKey},
		}
	}
	return values
}

func requiresLegacySessionManagerLeaseMigration(ctx context.Context, client kubernetes.Interface, namespace, deploymentName string) (bool, error) {
	deployment, err := client.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect session manager Deployment %s/%s: %w", namespace, deploymentName, err)
	}
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name != "session-manager" {
			continue
		}
		for _, env := range container.Env {
			if env.Name == "AGENTAPI_SESSION_MANAGER_ALLOCATION_LEASE_NAME" {
				return false, nil
			}
		}
	}
	return true, nil
}

func ensureManagerCredentials(ctx context.Context, client kubernetes.Interface, opts sessionManagerInstallOptions) (*installedManagerCredentials, error) {
	secrets := client.CoreV1().Secrets(opts.namespace)
	existing, err := secrets.Get(ctx, opts.connectionSecret, metav1.GetOptions{})
	if err == nil {
		if opts.registrationToken != "" {
			return nil, fmt.Errorf("connection Secret %s/%s already exists; --registration-token is only valid for the initial install; omit it for an upgrade, or remove the Secret in a controlled maintenance window to replace credentials", opts.namespace, opts.connectionSecret)
		}
		managerID, token := string(existing.Data["manager-id"]), string(existing.Data["connection-token"])
		if managerID == "" || token == "" {
			return nil, fmt.Errorf("secret %s/%s is missing manager-id or connection-token", opts.namespace, opts.connectionSecret)
		}
		credentials := &installedManagerCredentials{ManagerID: managerID, ConnectionToken: token}
		storedPool, storedUpstream := string(existing.Data["pool"]), string(existing.Data["upstream-url"])
		drifted := (storedPool != "" && storedPool != opts.pool) || (storedUpstream != "" && storedUpstream != apiBaseURL(opts.upstream))
		if !drifted && opts.registrationToken == "" {
			if verifyErr := verifyManagerCredential(ctx, opts.upstream, credentials); verifyErr == nil {
				if err = persistManagerCredentials(ctx, secrets, existing, opts, credentials); err != nil {
					return nil, err
				}
				return credentials, nil
			} else if readInstallAPIKey(opts) == "" {
				return nil, fmt.Errorf("existing manager credentials are rejected by the parent: %w; provide an API key to re-enroll", verifyErr)
			}
		}
		registration, enrollErr := enrollWithResolvedToken(ctx, opts)
		if enrollErr != nil {
			return nil, enrollErr
		}
		if err = persistManagerCredentials(ctx, secrets, existing, opts, registration); err != nil {
			return nil, err
		}
		return registration, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read connection Secret: %w", err)
	}
	registration, err := enrollWithResolvedToken(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err = persistManagerCredentials(ctx, secrets, nil, opts, registration); err != nil {
		return nil, err
	}
	return registration, nil
}

func enrollWithResolvedToken(ctx context.Context, opts sessionManagerInstallOptions) (*installedManagerCredentials, error) {
	if opts.registrationToken == "" {
		token, err := issueManagerRegistrationToken(ctx, opts)
		if err != nil {
			return nil, err
		}
		opts.registrationToken = token
	}
	return enrollKubernetesManager(ctx, opts)
}

func persistManagerCredentials(ctx context.Context, secrets typedcorev1.SecretInterface, existing *corev1.Secret, opts sessionManagerInstallOptions, credentials *installedManagerCredentials) error {
	secret := existing
	if secret == nil {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: opts.connectionSecret, Namespace: opts.namespace}, Type: corev1.SecretTypeOpaque}
	}
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations["helm.sh/resource-policy"] = "keep"
	secret.Data = map[string][]byte{
		"manager-id": []byte(credentials.ManagerID), "connection-token": []byte(credentials.ConnectionToken),
		"hmac-secret": []byte(credentials.ConnectionToken), "instance-id": []byte(opts.instanceID),
		"pool": []byte(opts.pool), "upstream-url": []byte(apiBaseURL(opts.upstream)),
	}
	var err error
	if existing == nil {
		_, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
	} else {
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("persist connection Secret: %w", err)
	}
	return nil
}

func issueManagerRegistrationToken(ctx context.Context, opts sessionManagerInstallOptions) (string, error) {
	apiKey := readInstallAPIKey(opts)
	if apiKey == "" {
		return "", errors.New("--registration-token is required unless a parent API key is available through --api-key-file or --api-key-env")
	}
	base := apiBaseURL(opts.upstream)
	listReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/session-managers", nil)
	if err != nil {
		return "", err
	}
	listReq.Header.Set("X-API-Key", apiKey)
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		return "", fmt.Errorf("list session managers: %w", err)
	}
	if listResp.StatusCode != http.StatusOK {
		defer listResp.Body.Close() //nolint:errcheck
		return "", responseError(listResp)
	}
	var listed struct {
		Managers []struct {
			ID     string            `json:"id"`
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"session_managers"`
	}
	if err = json.NewDecoder(listResp.Body).Decode(&listed); err != nil {
		_ = listResp.Body.Close()
		return "", err
	}
	_ = listResp.Body.Close()
	for _, manager := range listed.Managers {
		if manager.Name != opts.name || manager.Labels["namespace"] != opts.namespace || manager.Labels["release"] != opts.release {
			continue
		}
		req, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, base+"/session-managers/"+url.PathEscape(manager.ID)+"/registration-token", nil)
		if requestErr != nil {
			return "", requestErr
		}
		req.Header.Set("X-API-Key", apiKey)
		return requestRegistrationToken(req, http.StatusOK)
	}
	payload, _ := json.Marshal(map[string]any{"name": opts.name, "scope": opts.scope, "team_id": opts.teamID,
		"labels": map[string]string{"type": "kubernetes", "namespace": opts.namespace, "release": opts.release}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/session-managers/registration-tokens", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", apiKey)
	return requestRegistrationToken(req, http.StatusCreated)
}

func requestRegistrationToken(req *http.Request, expectedStatus int) (string, error) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("issue manager registration token: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != expectedStatus {
		return "", responseError(resp)
	}
	var result struct {
		RegistrationToken string `json:"registration_token"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.RegistrationToken == "" {
		return "", errors.New("registration response did not contain a token")
	}
	return result.RegistrationToken, nil
}

func readInstallAPIKey(opts sessionManagerInstallOptions) string {
	if opts.apiKeyFile != "" {
		data, err := os.ReadFile(opts.apiKeyFile)
		if err == nil {
			return strings.TrimSpace(string(data))
		}
		return ""
	}
	return strings.TrimSpace(os.Getenv(opts.apiKeyEnv))
}

func verifyManagerCredential(ctx context.Context, upstream string, credentials *installedManagerCredentials) error {
	if strings.TrimSpace(upstream) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBaseURL(upstream)+"/internal/session-managers/"+url.PathEscape(credentials.ManagerID)+"/runtime-profile", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+credentials.ConnectionToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return responseError(resp)
	}
	return nil
}

func enrollKubernetesManager(ctx context.Context, opts sessionManagerInstallOptions) (*installedManagerCredentials, error) {
	payload, _ := json.Marshal(map[string]any{"registration_token": opts.registrationToken, "instance_id": opts.instanceID,
		"labels":       map[string]string{"type": "kubernetes", "namespace": opts.namespace, "release": opts.release},
		"capabilities": []string{"runner_claim_v1", "direct_session_runtime_v1"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBaseURL(opts.upstream)+"/session-managers/enroll", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("enroll manager: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return nil, responseError(resp)
	}
	var result struct {
		ID              string `json:"id"`
		ConnectionToken string `json:"connection_token"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if result.ID == "" || result.ConnectionToken == "" {
		return nil, errors.New("enrollment response did not contain manager credentials")
	}
	return &installedManagerCredentials{ManagerID: result.ID, ConnectionToken: result.ConnectionToken}, nil
}

func ensureOpaqueSecret(ctx context.Context, client kubernetes.Interface, namespace, name, key string) error {
	secrets := client.CoreV1().Secrets(namespace)
	if _, err := secrets.Get(ctx, name, metav1.GetOptions{}); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	_, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace,
		Annotations: map[string]string{"helm.sh/resource-policy": "keep"}}, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{key: []byte(hex.EncodeToString(random))}}, metav1.CreateOptions{})
	return err
}

func apiBaseURL(raw string) string {
	return strings.TrimRight(raw, "/")
}
