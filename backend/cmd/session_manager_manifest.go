package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/pflag"
	"sigs.k8s.io/yaml"
)

type sessionManagerInstallManifest struct {
	Version        string                     `json:"version"`
	Kind           string                     `json:"kind"`
	Metadata       sessionManagerManifestMeta `json:"metadata"`
	Spec           sessionManagerManifestSpec `json:"spec"`
	ValueOverrides map[string]any             `json:"valueOverrides,omitempty"`
}

type sessionManagerManifestMeta struct {
	Name      *string `json:"name,omitempty"`
	Namespace *string `json:"namespace,omitempty"`
}

// sessionManagerManifestSpec mirrors the structured session-manager install inputs.
// Pointers preserve the distinction between an omitted value and an explicit
// empty/false value, which is important when overriding CLI defaults.
type sessionManagerManifestSpec struct {
	Type                               *string `json:"type,omitempty"`
	Upstream                           *string `json:"upstream,omitempty"`
	RegistrationToken                  *string `json:"registrationToken,omitempty"`
	RegistrationTokenFile              *string `json:"registrationTokenFile,omitempty"`
	APIKeyEnv                          *string `json:"apiKeyEnv,omitempty"`
	APIKeyFile                         *string `json:"apiKeyFile,omitempty"`
	Scope                              *string `json:"scope,omitempty"`
	TeamID                             *string `json:"teamId,omitempty"`
	Chart                              *string `json:"chart,omitempty"`
	ChartVersion                       *string `json:"chartVersion,omitempty"`
	Pool                               *string `json:"pool,omitempty"`
	DisplayName                        *string `json:"displayName,omitempty"`
	InstanceID                         *string `json:"instanceId,omitempty"`
	ConnectionSecret                   *string `json:"connectionSecret,omitempty"`
	InternalSecret                     *string `json:"internalSecret,omitempty"`
	ProvisionerSecret                  *string `json:"provisionerSecret,omitempty"`
	SessionServiceAccount              *string `json:"sessionServiceAccount,omitempty"`
	Persistence                        *bool   `json:"persistence,omitempty"`
	PersistenceBackend                 *string `json:"persistenceBackend,omitempty"`
	S3Bucket                           *string `json:"s3Bucket,omitempty"`
	S3Region                           *string `json:"s3Region,omitempty"`
	S3Prefix                           *string `json:"s3Prefix,omitempty"`
	S3Endpoint                         *string `json:"s3Endpoint,omitempty"`
	S3AccessKeyIDSecret                *string `json:"s3AccessKeyIdSecret,omitempty"`
	S3AccessKeyIDSecretKey             *string `json:"s3AccessKeyIdSecretKey,omitempty"`
	S3SecretAccessKeySecret            *string `json:"s3SecretAccessKeySecret,omitempty"`
	S3SecretAccessKeyKey               *string `json:"s3SecretAccessKeySecretKey,omitempty"`
	PersistenceS3Bucket                *string `json:"persistenceS3Bucket,omitempty"`
	PersistenceS3Region                *string `json:"persistenceS3Region,omitempty"`
	PersistenceS3Prefix                *string `json:"persistenceS3Prefix,omitempty"`
	PersistenceS3Endpoint              *string `json:"persistenceS3Endpoint,omitempty"`
	PersistenceS3AccessKeyIDSecret     *string `json:"persistenceS3AccessKeyIdSecret,omitempty"`
	PersistenceS3AccessKeyIDSecretKey  *string `json:"persistenceS3AccessKeyIdSecretKey,omitempty"`
	PersistenceS3SecretAccessKeySecret *string `json:"persistenceS3SecretAccessKeySecret,omitempty"`
	PersistenceS3SecretAccessKeyKey    *string `json:"persistenceS3SecretAccessKeySecretKey,omitempty"`
	Workspace                          *bool   `json:"workspace,omitempty"`
	WorkspaceS3Bucket                  *string `json:"workspaceS3Bucket,omitempty"`
	WorkspaceS3Region                  *string `json:"workspaceS3Region,omitempty"`
	WorkspaceS3Prefix                  *string `json:"workspaceS3Prefix,omitempty"`
	WorkspaceS3Endpoint                *string `json:"workspaceS3Endpoint,omitempty"`
	WorkspaceS3AccessKeyIDSecret       *string `json:"workspaceS3AccessKeyIdSecret,omitempty"`
	WorkspaceS3AccessKeyIDSecretKey    *string `json:"workspaceS3AccessKeyIdSecretKey,omitempty"`
	WorkspaceS3SecretAccessKeySecret   *string `json:"workspaceS3SecretAccessKeySecret,omitempty"`
	WorkspaceS3SecretAccessKeyKey      *string `json:"workspaceS3SecretAccessKeySecretKey,omitempty"`
	StorageClass                       *string `json:"storageClass,omitempty"`
	PersistenceSize                    *string `json:"persistenceSize,omitempty"`
	CreateNamespace                    *bool   `json:"createNamespace,omitempty"`
	Wait                               *bool   `json:"wait,omitempty"`
	SecretsOnly                        *bool   `json:"secretsOnly,omitempty"`
	Timeout                            *string `json:"timeout,omitempty"`
}

func loadSessionManagerInstallManifest(path string, flags *pflag.FlagSet, opts *sessionManagerInstallOptions) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read SessionManager manifest: %w", err)
	}
	var manifest sessionManagerInstallManifest
	if err := yaml.UnmarshalStrict(data, &manifest); err != nil {
		return fmt.Errorf("decode SessionManager manifest: %w", err)
	}
	if manifest.Version != "v1" {
		return fmt.Errorf("unsupported SessionManager manifest version %q (want v1)", manifest.Version)
	}
	if manifest.Kind != "SessionManager" {
		return fmt.Errorf("unsupported manifest kind %q (want SessionManager)", manifest.Kind)
	}
	setString := func(flag string, value *string, target *string) {
		if value != nil && !flags.Changed(flag) {
			*target = *value
		}
	}
	setBool := func(flag string, value *bool, target *bool) {
		if value != nil && !flags.Changed(flag) {
			*target = *value
		}
	}
	setString("release", manifest.Metadata.Name, &opts.release)
	setString("namespace", manifest.Metadata.Namespace, &opts.namespace)
	s := manifest.Spec
	setString("type", s.Type, &opts.targetType)
	effectiveType := opts.targetType
	if effectiveType == "" {
		effectiveType = "kubernetes"
	}
	if effectiveType == "kubernetes" {
		if manifest.Metadata.Name == nil || strings.TrimSpace(*manifest.Metadata.Name) == "" {
			return fmt.Errorf("metadata.name is required when spec.type is kubernetes")
		}
		if manifest.Metadata.Namespace == nil || strings.TrimSpace(*manifest.Metadata.Namespace) == "" {
			return fmt.Errorf("metadata.namespace is required when spec.type is kubernetes")
		}
	}
	setString("upstream", s.Upstream, &opts.upstream)
	setString("registration-token", s.RegistrationToken, &opts.registrationToken)
	setString("registration-token-file", s.RegistrationTokenFile, &opts.registrationTokenFile)
	setString("api-key-env", s.APIKeyEnv, &opts.apiKeyEnv)
	setString("api-key-file", s.APIKeyFile, &opts.apiKeyFile)
	setString("scope", s.Scope, &opts.scope)
	setString("team-id", s.TeamID, &opts.teamID)
	setString("chart", s.Chart, &opts.chart)
	setString("version", s.ChartVersion, &opts.version)
	setString("pool", s.Pool, &opts.pool)
	setString("name", s.DisplayName, &opts.name)
	setString("instance-id", s.InstanceID, &opts.instanceID)
	setString("connection-secret", s.ConnectionSecret, &opts.connectionSecret)
	setString("internal-secret", s.InternalSecret, &opts.internalSecret)
	setString("provisioner-secret", s.ProvisionerSecret, &opts.provisionerSecret)
	setString("session-service-account", s.SessionServiceAccount, &opts.sessionServiceAccount)
	setBool("persistence", s.Persistence, &opts.persistence)
	setString("persistence-backend", s.PersistenceBackend, &opts.persistenceBackend)
	setString("s3-bucket", s.S3Bucket, &opts.s3Bucket)
	setString("s3-region", s.S3Region, &opts.s3Region)
	setString("s3-prefix", s.S3Prefix, &opts.s3Prefix)
	setString("s3-endpoint", s.S3Endpoint, &opts.s3Endpoint)
	setString("s3-access-key-id-secret", s.S3AccessKeyIDSecret, &opts.s3AccessKeySecret)
	setString("s3-access-key-id-secret-key", s.S3AccessKeyIDSecretKey, &opts.s3AccessKeySecretKey)
	setString("s3-secret-access-key-secret", s.S3SecretAccessKeySecret, &opts.s3SecretKeySecret)
	setString("s3-secret-access-key-secret-key", s.S3SecretAccessKeyKey, &opts.s3SecretKeySecretKey)
	setString("persistence-s3-bucket", s.PersistenceS3Bucket, &opts.persistenceS3Bucket)
	setString("persistence-s3-region", s.PersistenceS3Region, &opts.persistenceS3Region)
	setString("persistence-s3-prefix", s.PersistenceS3Prefix, &opts.persistenceS3Prefix)
	setString("persistence-s3-endpoint", s.PersistenceS3Endpoint, &opts.persistenceS3Endpoint)
	setString("persistence-s3-access-key-id-secret", s.PersistenceS3AccessKeyIDSecret, &opts.persistenceS3AccessKeySecret)
	setString("persistence-s3-access-key-id-secret-key", s.PersistenceS3AccessKeyIDSecretKey, &opts.persistenceS3AccessKeySecretKey)
	setString("persistence-s3-secret-access-key-secret", s.PersistenceS3SecretAccessKeySecret, &opts.persistenceS3SecretKeySecret)
	setString("persistence-s3-secret-access-key-secret-key", s.PersistenceS3SecretAccessKeyKey, &opts.persistenceS3SecretKeySecretKey)
	setBool("workspace", s.Workspace, &opts.workspace)
	setString("workspace-s3-bucket", s.WorkspaceS3Bucket, &opts.workspaceS3Bucket)
	setString("workspace-s3-region", s.WorkspaceS3Region, &opts.workspaceS3Region)
	setString("workspace-s3-prefix", s.WorkspaceS3Prefix, &opts.workspaceS3Prefix)
	setString("workspace-s3-endpoint", s.WorkspaceS3Endpoint, &opts.workspaceS3Endpoint)
	setString("workspace-s3-access-key-id-secret", s.WorkspaceS3AccessKeyIDSecret, &opts.workspaceS3AccessKeySecret)
	setString("workspace-s3-access-key-id-secret-key", s.WorkspaceS3AccessKeyIDSecretKey, &opts.workspaceS3AccessKeySecretKey)
	setString("workspace-s3-secret-access-key-secret", s.WorkspaceS3SecretAccessKeySecret, &opts.workspaceS3SecretKeySecret)
	setString("workspace-s3-secret-access-key-secret-key", s.WorkspaceS3SecretAccessKeyKey, &opts.workspaceS3SecretKeySecretKey)
	setString("storage-class", s.StorageClass, &opts.storageClass)
	setString("persistence-size", s.PersistenceSize, &opts.persistenceSize)
	setBool("create-namespace", s.CreateNamespace, &opts.createNamespace)
	setBool("wait", s.Wait, &opts.wait)
	setBool("secrets-only", s.SecretsOnly, &opts.secretsOnly)
	setString("timeout", s.Timeout, &opts.timeout)
	opts.valueOverrides = manifest.ValueOverrides
	return nil
}
