package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
)

type kvStoreBackfillSecretOptions struct {
	branchCacheMaxEntries int
	from                  string
	to                    string
	namespace             string
	destinationNamespace  string
	destination           backfillSecretStoreConfig
	dryRun                bool
	overwrite             bool
	output                string
}

func newKVStoreBackfillSecretCommand() *cobra.Command {
	o := &kvStoreBackfillSecretOptions{}
	command := &cobra.Command{
		Use:   "backfill-secret SECRET_NAME [SECRET_NAME...]",
		Short: "Copy named Secrets between application KV stores",
		Long: `Copy explicitly named Secrets between application KV stores.

This command is intended for operational Secrets that are deliberately read
through the application persistence client but are not selected by the normal
application-resource migration allowlist. Source Secrets are never modified or
deleted.

Use --from primary --to secondary or --from secondary --to primary to select
stores configured through AGENTAPI_KV_STORE_PRIMARY_* and SECONDARY_*.
The destination must be Kubernetes or an encrypted database backend.
Without these flags, copy from Kubernetes to the configured database.
If its backend is unspecified, use encrypted libSQL.

Existing identical records are skipped. Different records are conflicts unless
--overwrite is specified. Use --dry-run first to preview the copy.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, names []string) error {
			if o.branchCacheMaxEntries <= 0 {
				return errors.New("--branch-cache-max-entries must be positive")
			}
			if o.output != "text" && o.output != "json" {
				return fmt.Errorf("unsupported output %q (must be text or json)", o.output)
			}
			options := *o
			options.destination = resolveBackfillSecretDestination(cmd, options.destination)
			return runKVStoreBackfillSecret(cmd.Context(), cmd, names, options)
		},
	}
	flags := command.Flags()
	flags.IntVar(&o.branchCacheMaxEntries, "branch-cache-max-entries", defaultMigrationBranchCacheMaxEntries, "maximum entries in each branch KMS cache on the source and destination")
	flags.StringVar(&o.from, "from", "", "configured source store (primary or secondary)")
	flags.StringVar(&o.to, "to", "", "configured destination store (primary or secondary)")
	command.MarkFlagsRequiredTogether("from", "to")
	flags.StringVarP(&o.namespace, "namespace", "n", resolveKubernetesNamespace(), "namespace containing the source Secrets")
	flags.StringVar(&o.destinationNamespace, "destination-namespace", "", "rewrite copied Secrets into this destination namespace")
	flags.StringVar(&o.destination.databaseURL, "database-url", "", "destination database URL")
	flags.StringVar(&o.destination.authToken, "auth-token", "", "destination libSQL authentication token")
	flags.StringVar(&o.destination.activeKeyID, "encryption-active-key-id", "", "active encryption key ID")
	flags.StringVar(&o.destination.keysJSON, "encryption-keys-json", "", "JSON object mapping key IDs to local keys or KMS key references")
	flags.StringVar(&o.destination.provider, "encryption-provider", "", "encryption provider")
	flags.StringVar(&o.destination.kmsRegion, "encryption-kms-region", "", "AWS KMS region")
	flags.BoolVar(&o.dryRun, "dry-run", false, "inspect Secrets and conflicts without copying")
	flags.BoolVar(&o.overwrite, "overwrite", false, "replace different Secrets that already exist in the destination")
	flags.StringVarP(&o.output, "output", "o", "text", "output format: text or json")
	for _, flag := range []string{"database-url", "auth-token", "encryption-active-key-id", "encryption-keys-json", "encryption-provider", "encryption-kms-region"} {
		command.MarkFlagsMutuallyExclusive("from", flag)
	}
	return protectKVStoreCommand(command)
}

func firstConfiguredValue(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

type backfillSecretStoreConfig struct {
	migrationStoreConfig
	provider, activeKeyID, kmsRegion, keysJSON string
}

func configuredBackfillSecretStore(role string) (backfillSecretStoreConfig, error) {
	if role != "primary" && role != "secondary" {
		return backfillSecretStoreConfig{}, fmt.Errorf("invalid store %q (must be primary or secondary)", role)
	}
	prefix := "AGENTAPI_KV_STORE_" + strings.ToUpper(role) + "_"
	backend := os.Getenv(prefix + "BACKEND")
	if backend == "" {
		return backfillSecretStoreConfig{}, fmt.Errorf("%sBACKEND is required", prefix)
	}
	return backfillSecretStoreConfig{
		migrationStoreConfig: migrationStoreConfig{
			backend:     backend,
			databaseURL: os.Getenv(prefix + "DATABASE_URL"),
			authToken:   os.Getenv(prefix + "AUTH_TOKEN"),
		},
		provider:    os.Getenv(prefix + "ENCRYPTION_PROVIDER"),
		activeKeyID: os.Getenv(prefix + "ENCRYPTION_ACTIVE_KEY_ID"),
		kmsRegion:   os.Getenv(prefix + "ENCRYPTION_KMS_REGION"),
		keysJSON:    os.Getenv(prefix + "ENCRYPTION_KEYS"),
	}, nil
}

func (c backfillSecretStoreConfig) wrap(ctx context.Context, store kvstore.Store, branchCacheMaxEntries int) (kvstore.Store, error) {
	return encryptedMigrationDestination(ctx, store, backendRequiresEncryption(c.backend), c.provider, c.activeKeyID, c.kmsRegion, c.keysJSON, branchCacheMaxEntries)
}

func defaultBackfillSecretDestination() backfillSecretStoreConfig {
	for _, role := range []string{"secondary", "primary"} {
		prefix := "AGENTAPI_KV_STORE_" + strings.ToUpper(role) + "_"
		if strings.TrimSpace(os.Getenv(prefix+"DATABASE_URL")) == "" {
			continue
		}
		config, err := configuredBackfillSecretStore(role)
		if err == nil {
			return config
		}
		break
	}
	return backfillSecretStoreConfig{
		migrationStoreConfig: migrationStoreConfig{
			backend:     "libsql-encrypted",
			databaseURL: firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL"), os.Getenv("AGENTAPI_KV_STORE_DATABASE_URL")),
			authToken:   firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_AUTH_TOKEN"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_AUTH_TOKEN"), os.Getenv("AGENTAPI_KV_STORE_AUTH_TOKEN")),
		},
		activeKeyID: firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID"), os.Getenv("AGENTAPI_KV_ENCRYPTION_ACTIVE_KEY_ID")),
		keysJSON:    firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS"), os.Getenv("AGENTAPI_KV_ENCRYPTION_KEYS")),
		provider:    firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_PROVIDER"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_PROVIDER"), os.Getenv("AGENTAPI_KV_ENCRYPTION_PROVIDER")),
		kmsRegion:   firstConfiguredValue(os.Getenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KMS_REGION"), os.Getenv("AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KMS_REGION"), os.Getenv("AGENTAPI_KV_ENCRYPTION_KMS_REGION")),
	}
}

func resolveBackfillSecretDestination(cmd *cobra.Command, options backfillSecretStoreConfig) backfillSecretStoreConfig {
	config := defaultBackfillSecretDestination()
	for _, flag := range []struct {
		name   string
		target *string
		value  string
	}{
		{"database-url", &config.databaseURL, options.databaseURL},
		{"auth-token", &config.authToken, options.authToken},
		{"encryption-active-key-id", &config.activeKeyID, options.activeKeyID},
		{"encryption-keys-json", &config.keysJSON, options.keysJSON},
		{"encryption-provider", &config.provider, options.provider},
		{"encryption-kms-region", &config.kmsRegion, options.kmsRegion},
	} {
		if cmd.Flags().Changed(flag.name) {
			*flag.target = flag.value
		}
	}
	return config
}

func runKVStoreBackfillSecret(ctx context.Context, command *cobra.Command, names []string, o kvStoreBackfillSecretOptions) error {
	sourceConfig := backfillSecretStoreConfig{migrationStoreConfig: migrationStoreConfig{backend: "kubernetes"}}
	destinationConfig := o.destination
	if command.Flags().Changed("from") {
		if o.from == o.to {
			return errors.New("--from and --to must select different stores")
		}
		var err error
		sourceConfig, err = configuredBackfillSecretStore(o.from)
		if err != nil {
			return fmt.Errorf("configure source: %w", err)
		}
		destinationConfig, err = configuredBackfillSecretStore(o.to)
		if err != nil {
			return fmt.Errorf("configure destination: %w", err)
		}
	} else if command.Flags().Changed("database-url") {
		destinationConfig.backend = "libsql-encrypted"
	}
	if destinationConfig.backend != "kubernetes" && !backendRequiresEncryption(destinationConfig.backend) {
		return errors.New("backfill destination must be kubernetes, libsql-encrypted, or postgres-encrypted")
	}

	source, destination, err := buildMigrationStores(ctx, sourceConfig.migrationStoreConfig, destinationConfig.migrationStoreConfig)
	if err != nil {
		return err
	}
	defer func() { _ = errors.Join(source.Close(), destination.Close()) }()
	wrappedSource, err := sourceConfig.wrap(ctx, source, o.branchCacheMaxEntries)
	if err != nil {
		return fmt.Errorf("configure source encryption: %w", err)
	}
	source = wrappedSource
	wrappedDestination, err := destinationConfig.wrap(ctx, destination, o.branchCacheMaxEntries)
	if err != nil {
		return fmt.Errorf("configure destination encryption: %w", err)
	}
	destination = wrappedDestination

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx, source, destination = bindNamedSecrets(ctx, source, destination, names, o)
	records, err := collectNamedSecretRecords(ctx, source, o.namespace, names)
	if err != nil {
		return err
	}
	result, backfillErr := migrateSelectedKVStoreRecords(ctx, source, destination, records, kvStoreMigrateOptions{
		namespace:            o.namespace,
		destinationNamespace: o.destinationNamespace,
		dryRun:               o.dryRun,
		overwrite:            o.overwrite,
	})
	if err := writeKVStoreMigrationResult(command.OutOrStdout(), result, o.output); err != nil {
		return err
	}
	return backfillErr
}

func collectNamedSecretRecords(ctx context.Context, source kvstore.Store, namespace string, names []string) ([]kvstore.Record, error) {
	unique := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, errors.New("Secret name must not be empty")
		}
		unique[name] = struct{}{}
	}
	sorted := make([]string, 0, len(unique))
	for name := range unique {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	records := make([]kvstore.Record, 0, len(sorted))
	for _, name := range sorted {
		record, err := source.Get(ctx, kvstore.KindSecret, namespace, name)
		if errors.Is(err, kvstore.ErrNotFound) {
			return nil, fmt.Errorf("source Secret %s/%s not found", namespace, name)
		}
		if err != nil {
			return nil, fmt.Errorf("read source Secret %s/%s: %w", namespace, name, err)
		}
		record.Version = 0
		records = append(records, record)
	}
	return records, nil
}
