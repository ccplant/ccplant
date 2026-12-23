package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	defaultMigrationBranchCacheMaxEntries = 4096
	defaultMigrationReadTimeout           = 30 * time.Second
	migrationProgressInterval             = 5 * time.Second
)

type kvStoreMigrateOptions struct {
	branchCacheMaxEntries                          int
	mode                                           string
	writersStopped                                 bool
	replaceDestination                             bool
	usageSourceURL, usageSourceToken               string
	sessionCountSourceURL, sessionCountSourceToken string
	namespace                                      string
	destinationNamespace                           string
	primaryBackend                                 string
	primaryDatabaseURL                             string
	primaryAuthToken                               string
	primaryEncryptionActiveKeyID                   string
	primaryEncryptionKeysJSON                      string
	primaryEncryptionProvider                      string
	primaryEncryptionKMSRegion                     string
	secondaryBackend                               string
	secondaryDatabaseURL                           string
	secondaryAuthToken                             string
	legacyDatabaseURL                              string
	legacyAuthToken                                string
	encryptionActiveKeyID                          string
	encryptionKeysJSON                             string
	encryptionProvider                             string
	encryptionKMSRegion                            string
	dryRun                                         bool
	overwrite                                      bool
	reconcile                                      bool
	deleteExtraneous                               bool
	databasePair                                   bool
	output                                         string
	readTimeout                                    time.Duration
	progress                                       io.Writer
}

type kvStoreMigrationEntry struct {
	Kind      kvstore.Kind `json:"kind"`
	Namespace string       `json:"namespace"`
	Key       string       `json:"key"`
	Status    string       `json:"status"`
}

type kvStoreMigrationResult struct {
	DryRun     bool                    `json:"dry_run"`
	Selected   int                     `json:"selected"`
	Copied     int                     `json:"copied"`
	Updated    int                     `json:"updated"`
	Skipped    int                     `json:"skipped"`
	Conflicts  int                     `json:"conflicts"`
	Deleted    int                     `json:"deleted,omitempty"`
	Extraneous int                     `json:"extraneous,omitempty"`
	Entries    []kvStoreMigrationEntry `json:"entries"`
}

func newKVStoreMigrateCommand() *cobra.Command {
	o := &kvStoreMigrateOptions{}
	command := &cobra.Command{
		Use:   "migrate",
		Short: "Migrate application KV data from the primary store to the secondary store",
		Long: `Copy application-owned Secret and ConfigMap documents from the configured primary store to the secondary store.

The command selects only resource families used by the application KV boundary;
operational resources such as Pod-mounted Secrets and Helm ConfigMaps are not
copied. Source objects are never modified or deleted.

Run the application with primary/secondary replication enabled before starting
an online migration. Runtime mutations and this command coordinate through
per-record destination locks, and the source is re-read while each lock is held.
Re-running is safe: identical destination records are skipped. A different
existing destination record is reported as a conflict unless --overwrite is
specified. Use --dry-run to inspect destination conflicts without writing
anything.

Use --reconcile to also identify application-owned records found only in the
secondary. They are reported and preserved unless --delete-extraneous is
specified. --overwrite is still required for differing values. For two
database backends, reconciliation covers all KV records in the namespace
except replication locks. Kubernetes pairs use the migration allowlist.

Use --mode=database for full libSQL to PostgreSQL transfers. This uses COPY
and includes statistics tables. Supply --writers-stopped after stopping writes
to all sources and to the destination. Database mode dry-run inventories sources.

Progress goes to stderr. Use --read-timeout to adjust the deadline for
store initialization and individual reads.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.branchCacheMaxEntries <= 0 {
				return errors.New("--branch-cache-max-entries must be positive")
			}
			if o.output != "text" && o.output != "json" {
				return fmt.Errorf("unsupported output %q (must be text or json)", o.output)
			}
			if o.readTimeout <= 0 {
				return errors.New("--read-timeout must be positive")
			}
			if o.deleteExtraneous && !o.reconcile {
				return errors.New("--delete-extraneous requires --reconcile")
			}
			options := *o
			options.progress = cmd.ErrOrStderr()
			primaryConfig, secondaryConfig, err := options.storeConfigs()
			if err != nil {
				return err
			}
			switch options.mode {
			case "database":
				return options.migrateDatabase(cmd, primaryConfig, secondaryConfig)
			case "records":
				if options.replaceDestination {
					return errors.New("--replace-destination requires --mode=database")
				}
			default:
				return fmt.Errorf("unsupported migration mode %q", options.mode)
			}
			options.databasePair = primaryConfig.backend != "kubernetes" && secondaryConfig.backend != "kubernetes"
			stop := options.reportWait("Initializing migration stores", true)
			stores, err := migrationRead(cmd.Context(), options.readTimeout, func(ctx context.Context) (migrationStores, error) {
				return options.openStores(ctx, primaryConfig, secondaryConfig)
			}, migrationStores.close)
			stop()
			if err != nil {
				return fmt.Errorf("initialize migration stores: %w", err)
			}

			result, migrateErr := migrateKVStores(cmd.Context(), stores.primary, stores.secondary, options)
			if errors.Is(migrateErr, context.DeadlineExceeded) || errors.Is(migrateErr, context.Canceled) {
				// Do not wait for a stalled native query when closing the stores.
				go stores.close()
			} else {
				defer stores.close()
			}
			if err := writeKVStoreMigrationResult(cmd.OutOrStdout(), result, o.output); err != nil {
				return err
			}
			return migrateErr
		},
	}
	flags := command.Flags()
	o.databaseFlags(command)
	flags.IntVar(&o.branchCacheMaxEntries, "branch-cache-max-entries", defaultMigrationBranchCacheMaxEntries, "maximum entries in each branch KMS cache on the source and destination")
	flags.StringVarP(&o.namespace, "namespace", "n", resolveKubernetesNamespace(), "Kubernetes namespace containing application KV data")
	flags.StringVar(&o.destinationNamespace, "destination-namespace", "", "rewrite copied records into this destination namespace")
	kvStoreEnvString(command, &o.primaryBackend, "primary-backend", "AGENTAPI_KV_STORE_PRIMARY_BACKEND", "primary backend (kubernetes, libsql, libsql-encrypted, or postgres-encrypted)")
	kvStoreEnvString(command, &o.primaryDatabaseURL, "primary-database-url", "AGENTAPI_KV_STORE_PRIMARY_DATABASE_URL", "primary database URL")
	kvStoreEnvString(command, &o.primaryAuthToken, "primary-auth-token", "AGENTAPI_KV_STORE_PRIMARY_AUTH_TOKEN", "primary libSQL authentication token")
	kvStoreEnvString(command, &o.primaryEncryptionActiveKeyID, "primary-encryption-active-key-id", "AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_ACTIVE_KEY_ID", "active key ID used to decrypt primary values")
	kvStoreEnvString(command, &o.primaryEncryptionKeysJSON, "primary-encryption-keys-json", "AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS", "JSON object mapping primary key IDs to local keys or KMS key references")
	kvStoreEnvString(command, &o.primaryEncryptionProvider, "primary-encryption-provider", "AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_PROVIDER", "primary encryption provider")
	kvStoreEnvString(command, &o.primaryEncryptionKMSRegion, "primary-encryption-kms-region", "AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KMS_REGION", "AWS region for a primary AWS KMS provider")
	kvStoreEnvString(command, &o.secondaryBackend, "secondary-backend", "AGENTAPI_KV_STORE_SECONDARY_BACKEND", "secondary backend (kubernetes, libsql, libsql-encrypted, or postgres-encrypted)")
	kvStoreEnvString(command, &o.secondaryDatabaseURL, "secondary-database-url", "AGENTAPI_KV_STORE_SECONDARY_DATABASE_URL", "secondary database URL")
	kvStoreEnvString(command, &o.secondaryAuthToken, "secondary-auth-token", "AGENTAPI_KV_STORE_SECONDARY_AUTH_TOKEN", "secondary libSQL authentication token")
	kvStoreEnvString(command, &o.legacyDatabaseURL, "database-url", "AGENTAPI_KV_STORE_DATABASE_URL", "deprecated: destination libSQL database URL")
	kvStoreEnvString(command, &o.legacyAuthToken, "auth-token", "AGENTAPI_KV_STORE_AUTH_TOKEN", "deprecated: destination libSQL authentication token")
	kvStoreEnvString(command, &o.encryptionActiveKeyID, "encryption-active-key-id", "AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_ACTIVE_KEY_ID", "active key ID used to encrypt destination values")
	kvStoreEnvString(command, &o.encryptionKeysJSON, "encryption-keys-json", "AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS", "JSON object mapping destination key IDs to local keys or KMS key references")
	kvStoreEnvString(command, &o.encryptionProvider, "encryption-provider", "AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_PROVIDER", "destination encryption provider (local, aws-kms, aws-kms-branch, aws-kms-branch-scoped, cloud-kms-branch, or cloud-kms-branch-scoped)")
	kvStoreEnvString(command, &o.encryptionKMSRegion, "encryption-kms-region", "AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KMS_REGION", "AWS region for a destination AWS KMS provider")
	flags.BoolVar(&o.dryRun, "dry-run", false, "inspect records and conflicts without writing to the secondary store")
	flags.BoolVar(&o.reconcile, "reconcile", false, "include secondary-only application records in the comparison")
	flags.BoolVar(&o.deleteExtraneous, "delete-extraneous", false, "delete application records found only in the secondary (requires --reconcile)")
	flags.BoolVar(&o.overwrite, "overwrite", false, "replace different records that already exist in the secondary store")
	flags.DurationVar(&o.readTimeout, "read-timeout", defaultMigrationReadTimeout, "maximum time for store initialization and each source or destination read")
	flags.StringVarP(&o.output, "output", "o", "text", "output format: text or json")
	return protectKVStoreCommand(command)
}

func encryptedMigrationDestination(ctx context.Context, store kvstore.Store, encryptionRequired bool, provider, activeKeyID, kmsRegion, keysJSON string, branchCacheMaxEntries int) (kvstore.Store, error) {
	if activeKeyID == "" && strings.TrimSpace(keysJSON) == "" {
		if encryptionRequired {
			return nil, errors.New("encrypted backend requires an encryption active key ID and encryption keys JSON")
		}
		return store, nil
	}
	if activeKeyID == "" || strings.TrimSpace(keysJSON) == "" {
		return nil, errors.New("both encryption active key ID and encryption keys JSON are required")
	}
	var keys map[string]string
	if err := json.Unmarshal([]byte(keysJSON), &keys); err != nil {
		return nil, fmt.Errorf("decode encryption keys JSON: %w", err)
	}
	var keyring kvstore.EnvelopeKeyring
	var err error
	switch provider {
	case "", "local":
		keyring, err = kvstore.NewLocalKeyring(activeKeyID, keys)
	case "aws-kms":
		keyring, err = kvstore.NewKMSKeyring(ctx, activeKeyID, kmsRegion, keys)
	case "aws-kms-branch", "aws-kms-branch-scoped", "cloud-kms-branch", "cloud-kms-branch-scoped":
		registry, ok := store.(kvstore.BranchKeyRegistry)
		if !ok {
			return nil, fmt.Errorf("encryption provider %q requires a branch key registry", provider)
		}
		switch provider {
		case "aws-kms-branch":
			keyring, err = kvstore.NewBranchKMSKeyring(ctx, activeKeyID, kmsRegion, keys, registry, 0, branchCacheMaxEntries)
		case "aws-kms-branch-scoped":
			keyring, err = kvstore.NewScopedBranchKMSKeyring(ctx, activeKeyID, kmsRegion, keys, registry, 0, branchCacheMaxEntries)
		case "cloud-kms-branch":
			keyring, err = kvstore.NewCloudBranchKMSKeyring(ctx, activeKeyID, keys, registry, 0, branchCacheMaxEntries)
		case "cloud-kms-branch-scoped":
			keyring, err = kvstore.NewScopedCloudBranchKMSKeyring(ctx, activeKeyID, keys, registry, 0, branchCacheMaxEntries)
		}
	default:
		return nil, fmt.Errorf("unsupported KV encryption provider %q", provider)
	}
	if err != nil {
		return nil, err
	}
	return kvstore.NewEncryptedStore(store, keyring)
}

func backendRequiresEncryption(backend string) bool {
	return backend == "libsql-encrypted" || backend == "postgres-encrypted"
}

type migrationStoreConfig struct {
	backend, databaseURL, authToken string
}

type migrationStores struct {
	primary, secondary kvstore.Store
}

func (s migrationStores) close() {
	// An initialization failure returns an empty pair.
	if s.primary != nil {
		_ = s.primary.Close()
		_ = s.secondary.Close()
	}
}

func (o kvStoreMigrateOptions) openStores(ctx context.Context, primaryConfig, secondaryConfig migrationStoreConfig) (migrationStores, error) {
	primary, secondary, err := buildMigrationStores(ctx, primaryConfig, secondaryConfig)
	if err != nil {
		return migrationStores{}, err
	}
	stores := migrationStores{primary, secondary}
	wrappedPrimary, err := encryptedMigrationDestination(ctx, primary, backendRequiresEncryption(primaryConfig.backend), o.primaryEncryptionProvider, o.primaryEncryptionActiveKeyID, o.primaryEncryptionKMSRegion, o.primaryEncryptionKeysJSON, o.branchCacheMaxEntries)
	if err != nil {
		stores.close()
		return migrationStores{}, fmt.Errorf("configure primary encryption: %w", err)
	}
	stores.primary = wrappedPrimary
	wrappedSecondary, err := encryptedMigrationDestination(ctx, secondary, backendRequiresEncryption(secondaryConfig.backend), o.encryptionProvider, o.encryptionActiveKeyID, o.encryptionKMSRegion, o.encryptionKeysJSON, o.branchCacheMaxEntries)
	if err != nil {
		stores.close()
		return migrationStores{}, fmt.Errorf("configure secondary encryption: %w", err)
	}
	stores.secondary = wrappedSecondary
	return stores, nil
}

func (o kvStoreMigrateOptions) storeConfigs() (migrationStoreConfig, migrationStoreConfig, error) {
	if o.primaryBackend == "" && o.secondaryBackend == "" && o.legacyDatabaseURL != "" {
		return migrationStoreConfig{backend: "kubernetes"}, migrationStoreConfig{backend: "libsql", databaseURL: o.legacyDatabaseURL, authToken: o.legacyAuthToken}, nil
	}
	if o.primaryBackend == "" || o.secondaryBackend == "" {
		return migrationStoreConfig{}, migrationStoreConfig{}, errors.New("primary and secondary backends are required (configure AGENTAPI_KV_STORE_PRIMARY_BACKEND and AGENTAPI_KV_STORE_SECONDARY_BACKEND)")
	}
	return migrationStoreConfig{backend: o.primaryBackend, databaseURL: o.primaryDatabaseURL, authToken: o.primaryAuthToken}, migrationStoreConfig{backend: o.secondaryBackend, databaseURL: o.secondaryDatabaseURL, authToken: o.secondaryAuthToken}, nil
}

func buildMigrationStores(ctx context.Context, primaryConfig, secondaryConfig migrationStoreConfig) (kvstore.Store, kvstore.Store, error) {
	var client kubernetes.Interface
	if primaryConfig.backend == "kubernetes" || secondaryConfig.backend == "kubernetes" {
		config, err := ctrl.GetConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("get Kubernetes config: %w", err)
		}
		client, err = kubernetes.NewForConfig(config)
		if err != nil {
			return nil, nil, fmt.Errorf("create Kubernetes client: %w", err)
		}
	}
	primary, err := buildMigrationStore(ctx, primaryConfig, client)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize primary store: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = primary.Close()
		return nil, nil, err
	}
	secondary, err := buildMigrationStore(ctx, secondaryConfig, client)
	if err != nil {
		_ = primary.Close()
		return nil, nil, fmt.Errorf("initialize secondary store: %w", err)
	}
	return primary, secondary, nil
}

func buildMigrationStore(ctx context.Context, config migrationStoreConfig, client kubernetes.Interface) (kvstore.Store, error) {
	switch config.backend {
	case "kubernetes":
		return kvstore.NewKubernetesStore(client), nil
	case "libsql", "libsql-encrypted":
		if strings.TrimSpace(config.databaseURL) == "" {
			return nil, errors.New("database URL is required for libsql")
		}
		return kvstore.NewLibSQLStore(ctx, config.databaseURL, config.authToken)
	case "postgres-encrypted":
		return kvstore.NewPostgreSQLStore(ctx, config.databaseURL)
	default:
		return nil, fmt.Errorf("unsupported backend %q", config.backend)
	}
}

func (o kvStoreMigrateOptions) reportWait(stage string, announce bool) func() {
	if o.progress == nil {
		return func() {}
	}
	if announce {
		_, _ = fmt.Fprintln(o.progress, stage)
	}
	start := time.Now()
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(migrationProgressInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_, _ = fmt.Fprintf(o.progress, "%s (elapsed %s)\n", stage, time.Since(start).Round(time.Second))
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func migrationRead[T any](ctx context.Context, timeout time.Duration, read func(context.Context) (T, error), discard func(T)) (T, error) {
	if timeout == 0 {
		return read(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var zero T
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	type response struct {
		value T
		err   error
	}
	responses := make(chan response)
	// Native libSQL queries do not observe the Go context during execution.
	go func() {
		value, err := read(ctx)
		select {
		case responses <- response{value, err}:
		case <-ctx.Done():
			if discard != nil {
				discard(value)
			}
		}
	}()
	select {
	case result := <-responses:
		if ctx.Err() == nil {
			return result.value, result.err
		}
		if discard != nil {
			go discard(result.value)
		}
	case <-ctx.Done():
	}
	return zero, ctx.Err()
}

type migrationLockStore struct {
	kvstore.Store
	readTimeout time.Duration
}

func (s migrationLockStore) Get(ctx context.Context, kind kvstore.Kind, namespace, key string) (kvstore.Record, error) {
	return migrationRead(ctx, s.readTimeout, func(ctx context.Context) (kvstore.Record, error) {
		return s.Store.Get(ctx, kind, namespace, key)
	}, nil)
}

func migrateKVStores(ctx context.Context, source, destination kvstore.Store, options kvStoreMigrateOptions) (kvStoreMigrationResult, error) {
	records, err := options.collectRecords(ctx, source)
	if err != nil {
		return kvStoreMigrationResult{DryRun: options.dryRun, Entries: []kvStoreMigrationEntry{}}, err
	}
	if options.reconcile {
		destinationOptions := options
		if options.destinationNamespace != "" {
			destinationOptions.namespace = options.destinationNamespace
		}
		existing, err := destinationOptions.collectRecords(ctx, destination)
		if err != nil {
			return kvStoreMigrationResult{DryRun: options.dryRun, Entries: []kvStoreMigrationEntry{}}, err
		}
		type identity struct {
			kind           kvstore.Kind
			namespace, key string
		}
		seen := make(map[identity]struct{}, len(records))
		for _, record := range records {
			seen[identity{record.Kind, record.Namespace, record.Key}] = struct{}{}
		}
		for _, record := range existing {
			if options.destinationNamespace != "" {
				record.Namespace = options.namespace
			}
			key := identity{record.Kind, record.Namespace, record.Key}
			if _, exists := seen[key]; !exists {
				records = append(records, record)
			}
		}
	}
	return migrateSelectedKVStoreRecords(ctx, source, destination, records, options)
}

func migrateSelectedKVStoreRecords(ctx context.Context, source, destination kvstore.Store, records []kvstore.Record, options kvStoreMigrateOptions) (kvStoreMigrationResult, error) {
	result := kvStoreMigrationResult{DryRun: options.dryRun, Entries: []kvStoreMigrationEntry{}}
	result.Selected = len(records)

	if options.progress != nil {
		_, _ = fmt.Fprintf(options.progress, "Selected %d record(s) for migration\n", result.Selected)
	}
	lastProgress := time.Now()
	lockStore := migrationLockStore{Store: destination, readTimeout: options.readTimeout}
	for i, selected := range records {
		destinationNamespace := selected.Namespace
		if options.destinationNamespace != "" {
			destinationNamespace = options.destinationNamespace
		}
		entry := kvStoreMigrationEntry{Kind: selected.Kind, Namespace: destinationNamespace, Key: selected.Key}
		migrate := func(lockCtx context.Context) error {
			// The initial scan only selects work. Re-read the source while holding
			// the same destination lock used by replicated request writes so a
			// concurrent delete cannot be undone by a stale backfill.
			source, sourceErr := migrationRead(lockCtx, options.readTimeout, func(readCtx context.Context) (kvstore.Record, error) {
				return source.Get(readCtx, selected.Kind, selected.Namespace, selected.Key)
			}, nil)
			if errors.Is(sourceErr, kvstore.ErrNotFound) {
				if options.reconcile {
					return options.reconcileMissingSource(lockCtx, destination, &entry, &result)
				}
				entry.Status = "source-deleted"
				result.Skipped++
				return nil
			}
			if sourceErr != nil {
				return fmt.Errorf("re-read source %s/%s: %w", selected.Kind, selected.Key, sourceErr)
			}
			source.Namespace = destinationNamespace
			// Labels are denormalized metadata and older stores can contain stale
			// values. Destinations derive the canonical labels from the document.
			if !options.reconcile || !options.databasePair {
				source.Labels = nil
			}
			existing, getErr := migrationRead(lockCtx, options.readTimeout, func(readCtx context.Context) (kvstore.Record, error) {
				return destination.Get(readCtx, source.Kind, source.Namespace, source.Key)
			}, nil)
			switch {
			case errors.Is(getErr, kvstore.ErrNotFound):
				if options.dryRun {
					entry.Status = "would-copy"
					result.Copied++
					return nil
				}
				if _, createErr := destination.Create(lockCtx, source); createErr != nil {
					return fmt.Errorf("copy %s/%s: %w", source.Kind, source.Key, createErr)
				}
				entry.Status = "copied"
				result.Copied++
			case getErr != nil:
				return fmt.Errorf("read destination %s/%s: %w", source.Kind, source.Key, getErr)
			case bytes.Equal(existing.Value, source.Value) &&
				(!options.reconcile || !options.databasePair || (maps.Equal(existing.Labels, source.Labels) && existing.OwnerScope == source.OwnerScope)):
				entry.Status = "skipped"
				result.Skipped++
			case options.overwrite:
				if options.dryRun {
					entry.Status = "would-update"
					result.Updated++
					return nil
				}
				source.Version = existing.Version
				if _, updateErr := destination.Update(lockCtx, source); updateErr != nil {
					return fmt.Errorf("update %s/%s: %w", source.Kind, source.Key, updateErr)
				}
				entry.Status = "updated"
				result.Updated++
			default:
				entry.Status = "conflict"
				result.Conflicts++
			}
			return nil
		}
		stop := options.reportWait(fmt.Sprintf("Processing record %d/%d", i+1, result.Selected), i == 0)
		var err error
		if options.dryRun {
			err = migrate(ctx)
		} else {
			target := kvstore.Record{Kind: selected.Kind, Namespace: destinationNamespace, Key: selected.Key}
			// Keep each locked operation shorter than the lock lease.
			lockCtx, cancel := context.WithTimeout(ctx, time.Minute)
			err = kvstore.WithRecordLock(lockCtx, lockStore, target, migrate)
			cancel()
		}
		stop()
		if err != nil {
			return result, err
		}
		result.Entries = append(result.Entries, entry)
		if options.progress != nil && (time.Since(lastProgress) >= migrationProgressInterval || i+1 == result.Selected) {
			_, _ = fmt.Fprintf(options.progress, "Processed %d/%d record(s)\n", i+1, result.Selected)
			lastProgress = time.Now()
		}
	}
	if result.Conflicts > 0 {
		return result, fmt.Errorf("migration found %d conflicting destination record(s); rerun with --overwrite after review", result.Conflicts)
	}
	return result, nil
}

func (o kvStoreMigrateOptions) reconcileMissingSource(ctx context.Context, destination kvstore.Store, entry *kvStoreMigrationEntry, result *kvStoreMigrationResult) error {
	existing, err := (migrationLockStore{Store: destination, readTimeout: o.readTimeout}).Get(ctx, entry.Kind, entry.Namespace, entry.Key)
	switch {
	case errors.Is(err, kvstore.ErrNotFound):
		entry.Status = "skipped"
		result.Skipped++
		return nil
	case err != nil:
		return fmt.Errorf("read secondary-only candidate %s/%s: %w", entry.Kind, entry.Key, err)
	}
	owned, err := o.includesRecord(existing)
	if err != nil {
		return err
	}
	if !owned {
		entry.Status = "skipped"
		result.Skipped++
		return nil
	}
	entry.Status = "secondary-only"
	result.Extraneous++
	if !o.deleteExtraneous {
		return nil
	}
	if o.dryRun {
		entry.Status = "would-delete"
	} else {
		if err := destination.Delete(ctx, entry.Kind, entry.Namespace, entry.Key, existing.Version); err != nil {
			return fmt.Errorf("delete secondary-only record %s/%s: %w", entry.Kind, entry.Key, err)
		}
		entry.Status = "deleted"
	}
	result.Deleted++
	return nil
}

func migrateKubernetesKV(ctx context.Context, client kubernetes.Interface, destination kvstore.Store, options kvStoreMigrateOptions) (kvStoreMigrationResult, error) {
	return migrateKVStores(ctx, kvstore.NewKubernetesStore(client), destination, options)
}

func collectApplicationKVRecords(ctx context.Context, client kubernetes.Interface, namespace string) ([]kvstore.Record, error) {
	return collectApplicationKVStoreRecords(ctx, kvstore.NewKubernetesStore(client), namespace)
}

func collectApplicationKVStoreRecords(ctx context.Context, source kvstore.Store, namespace string) ([]kvstore.Record, error) {
	return (kvStoreMigrateOptions{namespace: namespace}).collectRecords(ctx, source)
}

func (o kvStoreMigrateOptions) collectRecords(ctx context.Context, source kvstore.Store) ([]kvstore.Record, error) {
	scanner, ok := source.(kvstore.Scanner)
	if !ok {
		return nil, errors.New("source KV store does not support administrative scanning")
	}
	scan := func(kind kvstore.Kind, description string) ([]kvstore.Record, error) {
		stop := o.reportWait("Listing source "+description, true)
		defer stop()
		query := kvstore.ScanQuery{Kind: kind, Namespace: o.namespace}
		return migrationRead(ctx, o.readTimeout, func(readCtx context.Context) ([]kvstore.Record, error) {
			return scanner.Scan(readCtx, query)
		}, nil)
	}
	secrets, err := scan(kvstore.KindSecret, "Secrets")
	if err != nil {
		return nil, fmt.Errorf("list source Secrets: %w", err)
	}
	configMaps, err := scan(kvstore.KindConfigMap, "ConfigMaps")
	if err != nil {
		return nil, fmt.Errorf("list source ConfigMaps: %w", err)
	}

	records := make([]kvstore.Record, 0, len(secrets)+len(configMaps))
	for _, scanned := range [][]kvstore.Record{secrets, configMaps} {
		for _, record := range scanned {
			owned, err := o.includesRecord(record)
			if err != nil {
				return nil, err
			}
			if owned {
				record.Version = 0
				records = append(records, record)
			}
		}
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Kind == records[j].Kind {
			return records[i].Key < records[j].Key
		}
		return records[i].Kind < records[j].Kind
	})
	return records, nil
}

func (o kvStoreMigrateOptions) includesRecord(record kvstore.Record) (bool, error) {
	if kvstore.IsReplicationRecordLock(record) {
		return false, nil
	}
	if o.reconcile && o.databasePair {
		return true, nil
	}
	switch record.Kind {
	case kvstore.KindSecret:
		var object corev1.Secret
		if err := json.Unmarshal(record.Value, &object); err != nil {
			return false, fmt.Errorf("decode Secret/%s: %w", record.Key, err)
		}
		return isApplicationKVSecret(&object), nil
	case kvstore.KindConfigMap:
		var object corev1.ConfigMap
		if err := json.Unmarshal(record.Value, &object); err != nil {
			return false, fmt.Errorf("decode ConfigMap/%s: %w", record.Key, err)
		}
		return isApplicationKVConfigMap(&object), nil
	default:
		return false, nil
	}
}

func isApplicationKVSecret(secret *corev1.Secret) bool {
	if hasAgentAPILabel(secret.Labels) {
		return true
	}
	// Provider connection and identity data predates the agentapi.proxy label
	// namespace. Keep these persistent records in the migration allowlist
	// without also copying short-lived OAuth states or broker leases.
	for _, label := range []string{
		"agentapi.ccplant.io/github-connection",
		"agentapi.ccplant.io/github-identity",
		"agentapi.ccplant.io/github-principal",
		"agentapi.ccplant.io/google-connection",
		"agentapi.ccplant.io/google-identity",
	} {
		if secret.Labels[label] == "true" {
			return true
		}
	}
	// The pre-v2 schedule store was a fixed-name Secret without labels.
	return secret.Name == "agentapi-schedules"
}

func hasAgentAPILabel(labels map[string]string) bool {
	for key := range labels {
		if strings.HasPrefix(key, "agentapi.proxy/") {
			return true
		}
	}
	return false
}

func isApplicationKVConfigMap(configMap *corev1.ConfigMap) bool {
	switch configMap.Name {
	case "agentapi-session-shares", "agentapi-user-team-mapping", "agentapi-slack-channel-cache":
		// Include fixed-name stores created before their identifying labels were
		// introduced or repaired by a subsequent write.
		return true
	}
	return hasAgentAPILabel(configMap.Labels)
}

func writeKVStoreMigrationResult(w io.Writer, result kvStoreMigrationResult, output string) error {
	if output == "json" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	}
	mode := "migration"
	if result.DryRun {
		mode = "dry run"
	}
	for _, entry := range result.Entries {
		if _, err := fmt.Fprintf(w, "%-12s %s/%s\n", entry.Status, entry.Kind, entry.Key); err != nil {
			return err
		}
	}
	if result.Extraneous > 0 {
		if _, err := fmt.Fprintf(w, "secondary-only=%d deleted=%d\n", result.Extraneous, result.Deleted); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s: selected=%d copied=%d updated=%d skipped=%d conflicts=%d\n",
		mode, result.Selected, result.Copied, result.Updated, result.Skipped, result.Conflicts)
	return err
}
