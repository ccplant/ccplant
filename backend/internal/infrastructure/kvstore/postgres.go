package kvstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

const postgresDriverName = "pgx"

// PostgreSQLStore persists only encrypted application KV documents. Callers
// construct it through the postgres-encrypted backend and wrap it in
// EncryptedStore before it is exposed to repositories.
type PostgreSQLStore struct {
	db              *sql.DB
	encryptedValues bool
}

func NewPostgreSQLStore(ctx context.Context, databaseURL string) (*PostgreSQLStore, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("PostgreSQL database URL is required")
	}
	db, err := sql.Open(postgresDriverName, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL database: %w", err)
	}
	// Keep one API process from exhausting a shared PostgreSQL deployment.
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect PostgreSQL database: %w", err)
	}
	store := &PostgreSQLStore{db: db, encryptedValues: true}
	if err := store.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *PostgreSQLStore) initialize(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(694518391, 1)`); err != nil {
		return err
	}
	if err := initializePostgreSQLResourceTables(ctx, tx); err != nil {
		return fmt.Errorf("initialize PostgreSQL resource tables: %w", err)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS agentapi_kv_branch_keys (
provider TEXT NOT NULL, key_id TEXT NOT NULL, generation BIGINT NOT NULL,
kms_key_ref TEXT NOT NULL, wrapped_key BYTEA NOT NULL, status TEXT NOT NULL,
scope TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL,
PRIMARY KEY (provider, key_id, scope, generation))`,
		`CREATE UNIQUE INDEX IF NOT EXISTS agentapi_kv_branch_keys_active_scope
ON agentapi_kv_branch_keys(provider, key_id, scope) WHERE status = 'active'`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize PostgreSQL KV schema: %w", err)
		}
	}
	return tx.Commit()
}

func (s *PostgreSQLStore) expectEncryptedValues() { s.encryptedValues = true }

func (s *PostgreSQLStore) validateValueMode(value []byte) error {
	if !isEnvelopeCandidate(value) {
		return ErrPlaintextInEncryptedStore
	}
	return nil
}

func (s *PostgreSQLStore) Close() error { return s.db.Close() }

func (s *PostgreSQLStore) Create(ctx context.Context, record Record) (Record, error) {
	updated, err := s.ApplyAtomically(ctx, []Mutation{{Type: MutationCreate, Record: record}})
	if err != nil {
		return Record{}, err
	}
	return updated[0], nil
}

func (s *PostgreSQLStore) Update(ctx context.Context, record Record) (Record, error) {
	updated, err := s.ApplyAtomically(ctx, []Mutation{{Type: MutationUpdate, Record: record}})
	if err != nil {
		return Record{}, err
	}
	return updated[0], nil
}

func (s *PostgreSQLStore) Get(ctx context.Context, kind Kind, namespace, key string) (Record, error) {
	record := Record{Kind: kind, Namespace: namespace, Key: key}
	var metadata []byte
	columns := "version, metadata, owner_scope, value"
	const predicate = "namespace = $1 AND key = $2"
	var statement string
	var task bool
	fields := []any{&record.Version, &metadata, &record.OwnerScope, &record.Value}
	if kind == KindConfigMap && protectedTaskTable(ctx, "agentapi_tasks") {
		columns += ", tableoid = 'agentapi_tasks'::regclass"
		fields = append(fields, &task)
	}
	if table := resourceTableForKey(kind, key); table != "" {
		statement = "SELECT " + columns + " FROM " + table + " WHERE " + predicate
	} else {
		statement = postgresResourceSelect(kind, columns, predicate)
	}
	if statement == "" {
		return Record{}, ErrNotFound
	}
	err := s.db.QueryRowContext(ctx, statement, namespace, key).
		Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("get PostgreSQL resource: %w", err)
	}
	if task {
		return Record{}, errRetiredTask
	}
	return s.decode(record, metadata)
}

func (s *PostgreSQLStore) Delete(ctx context.Context, kind Kind, namespace, key string, version int64) error {
	record := Record{Kind: kind, Namespace: namespace, Key: key, Version: version}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPostgreSQLIdentity(ctx, tx, record); err != nil {
		return err
	}
	if _, err := s.deleteTx(ctx, tx, record); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgreSQLStore) List(ctx context.Context, query Query) ([]Record, error) {
	if err := ValidateListQuery(query); err != nil {
		return nil, err
	}
	return s.list(ctx, query, false)
}

func (s *PostgreSQLStore) Scan(ctx context.Context, query ScanQuery) ([]Record, error) {
	return s.list(ctx, Query{Kind: query.Kind, Namespace: query.Namespace}, true)
}

func (s *PostgreSQLStore) list(ctx context.Context, query Query, scan bool) ([]Record, error) {
	kind, namespace, keyPrefix := query.Kind, query.Namespace, query.KeyPrefix
	selector, err := labels.Parse(query.LabelSelector)
	if err != nil {
		return nil, fmt.Errorf("parse label selector: %w", err)
	}
	predicate := "namespace = $1"
	args := []any{namespace}
	if keyPrefix != "" {
		if upper, ok := stringPrefixUpperBound(keyPrefix); ok {
			predicate += ` AND key >= $2 AND key < $3`
			args = append(args, keyPrefix, upper)
		} else {
			predicate += ` AND starts_with(key, $2)`
			args = append(args, keyPrefix)
		}
	}
	var table string
	if !scan {
		table = resourceTableForList(query, selector)
		if table == "" {
			table = postgresDefaultTable(kind)
		}
	}
	predicate, args, err = postgresListLabelFilter(table, selector, predicate, args)
	if err != nil {
		return nil, err
	}

	const columns = "key, version, metadata, owner_scope, value"
	var statement string
	if scan {
		statement = postgresResourceSelect(kind, columns, predicate)
	} else if table != "" {
		statement = "SELECT " + columns + " FROM " + table + " WHERE " + predicate
	}
	if statement == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("list PostgreSQL KV records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var records []Record
	for rows.Next() {
		record := Record{Kind: kind, Namespace: namespace}
		var metadata []byte
		if err := rows.Scan(&record.Key, &record.Version, &metadata, &record.OwnerScope, &record.Value); err != nil {
			return nil, fmt.Errorf("scan PostgreSQL KV record: %w", err)
		}
		record, err = s.decode(record, metadata)
		if err != nil {
			return nil, err
		}
		if selector.Matches(labels.Set(record.Labels)) {
			records = append(records, record)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Key < records[j].Key })
	return records, nil
}

func postgresListLabelFilter(table string, selector labels.Selector, predicate string, args []any) (string, []any, error) {
	if hash, exact := selector.RequiresExactMatch(sessionIDHashLabel); table == githubBrokerLeaseTable && exact {
		args = append(args, hash)
		return predicate + fmt.Sprintf(" AND %s = $%d", postgresSessionIDHash, len(args)), args, nil
	}
	// Use one positive selector requirement to narrow the database read.
	// Kubernetes selector matching below applies the complete expression.
	requirements, _ := selector.Requirements()
	for _, requirement := range requirements {
		switch requirement.Operator() {
		case selection.Equals, selection.DoubleEquals, selection.In:
			var matches []string
			for _, value := range requirement.Values().List() {
				metadata, err := json.Marshal(map[string]map[string]string{
					"labels": {requirement.Key(): value},
				})
				if err != nil {
					return "", nil, err
				}
				args = append(args, string(metadata))
				matches = append(matches, fmt.Sprintf("metadata @> $%d::jsonb", len(args)))
			}
			if len(matches) != 0 {
				return predicate + " AND (" + strings.Join(matches, " OR ") + ")", args, nil
			}
		}
	}
	return predicate, args, nil
}

func (s *PostgreSQLStore) decode(record Record, metadata []byte) (Record, error) {
	var err error
	record.Labels, err = unmarshalRecordMetadata(metadata)
	if err != nil {
		return Record{}, fmt.Errorf("decode PostgreSQL KV metadata: %w", err)
	}
	if err := s.validateValueMode(record.Value); err != nil {
		return Record{}, err
	}
	return record, nil
}

func (s *PostgreSQLStore) ApplyAtomically(ctx context.Context, mutations []Mutation) ([]Record, error) {
	if len(mutations) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin atomic PostgreSQL KV update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	updated := make([]Record, len(mutations))
	for i, mutation := range mutations {
		record := mutation.Record
		if mutation.Type != MutationDelete {
			if err := s.validateValueMode(record.Value); err != nil {
				return nil, err
			}
		}
		if err := lockPostgreSQLIdentity(ctx, tx, record); err != nil {
			return nil, err
		}
		switch mutation.Type {
		case MutationCreate:
			updated[i], err = s.createTx(ctx, tx, record)
		case MutationUpdate:
			updated[i], err = s.updateTx(ctx, tx, record)
		case MutationDelete:
			updated[i], err = s.deleteTx(ctx, tx, record)
			if errors.Is(err, ErrNotFound) {
				err = ErrConflict
			}
		default:
			return nil, fmt.Errorf("unsupported atomic mutation %q", mutation.Type)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit atomic PostgreSQL KV update: %w", err)
	}
	return updated, nil
}

// The compatibility API identifies a resource by kind, namespace and key.
// Serialize mutations of the same identity even when its labels route it
// to a different resource table.
func lockPostgreSQLIdentity(ctx context.Context, tx *sql.Tx, record Record) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(
hashtextextended(jsonb_build_array($1::text, $2::text, $3::text)::text, 0))`,
		record.Kind, record.Namespace, record.Key)
	return err
}

func postgresTableContaining(ctx context.Context, tx *sql.Tx, record Record) (string, error) {
	statement := postgresResourceSelect(record.Kind, "", "namespace = $1 AND key = $2")
	if statement == "" {
		return "", ErrNotFound
	}
	var table string
	err := tx.QueryRowContext(ctx, statement,
		record.Namespace, record.Key).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return table, err
}

func insertPostgreSQLResource(ctx context.Context, tx *sql.Tx, table string, record Record) (Record, error) {
	metadata, err := marshalRecordMetadata(record.Labels)
	if err != nil {
		return Record{}, err
	}
	record.OwnerScope = ownerScopeForRecord(record)
	_, err = tx.ExecContext(ctx, "INSERT INTO "+table+" ("+postgresRecordColumns+") VALUES ($1,$2,$3,$4,$5,$6,$7)",
		record.Namespace, record.Key, record.Version, record.Value, time.Now().UTC(), record.OwnerScope, string(metadata))
	if isPostgreSQLUniqueViolation(err) {
		return Record{}, ErrConflict
	}
	if err != nil {
		return Record{}, fmt.Errorf("insert PostgreSQL resource: %w", err)
	}
	return record, nil
}

func (s *PostgreSQLStore) createTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	table := postgresTableForRecord(record)
	if table == "" {
		return Record{}, fmt.Errorf("unsupported PostgreSQL resource kind %q", record.Kind)
	}
	if _, err := postgresTableContaining(ctx, tx, record); err == nil {
		return Record{}, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return Record{}, err
	}
	record.Version = initialRecordVersion(record)
	return insertPostgreSQLResource(ctx, tx, table, record)
}

func (s *PostgreSQLStore) updateTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	table, err := postgresTableContaining(ctx, tx, record)
	if errors.Is(err, ErrNotFound) {
		return Record{}, ErrConflict
	}
	if err != nil {
		return Record{}, err
	}
	if protectedTaskTable(ctx, table) {
		return Record{}, errRetiredTask
	}
	destination := postgresTableForRecord(record)
	if table != destination {
		if err := deletePostgreSQLResource(ctx, tx, table, record); err != nil {
			return Record{}, err
		}
		record.Version++
		return insertPostgreSQLResource(ctx, tx, destination, record)
	}

	metadata, err := marshalRecordMetadata(record.Labels)
	if err != nil {
		return Record{}, err
	}
	record.OwnerScope = ownerScopeForRecord(record)
	result, err := tx.ExecContext(ctx, "UPDATE "+table+` SET version = version + 1,
metadata = $1, owner_scope = $2, value = $3, updated_at = $4
WHERE namespace = $5 AND key = $6 AND version = $7`, string(metadata), record.OwnerScope,
		record.Value, time.Now().UTC(), record.Namespace, record.Key, record.Version)
	if err := checkPostgreSQLMutation(result, err); err != nil {
		return Record{}, err
	}
	record.Version++
	return record, nil
}

func (s *PostgreSQLStore) deleteTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	table, err := postgresTableContaining(ctx, tx, record)
	if err != nil {
		return Record{}, err
	}
	if protectedTaskTable(ctx, table) {
		return Record{}, errRetiredTask
	}
	if err := deletePostgreSQLResource(ctx, tx, table, record); err != nil {
		return Record{}, err
	}
	return record, nil
}

func deletePostgreSQLResource(ctx context.Context, tx *sql.Tx, table string, record Record) error {
	result, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE namespace = $1 AND key = $2 AND version = $3",
		record.Namespace, record.Key, record.Version)
	return checkPostgreSQLMutation(result, err)
}

func checkPostgreSQLMutation(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrConflict
	}
	return nil
}

func (s *PostgreSQLStore) GetActiveBranchKey(ctx context.Context, provider, keyID, scope string) (BranchKeyRecord, error) {
	var record BranchKeyRecord
	err := s.db.QueryRowContext(ctx, `SELECT provider, key_id, scope, generation, kms_key_ref, wrapped_key, created_at
FROM agentapi_kv_branch_keys WHERE provider = $1 AND key_id = $2 AND scope = $3 AND status = 'active'`, provider, keyID, scope).
		Scan(&record.Provider, &record.KeyID, &record.Scope, &record.Generation, &record.KMSKeyRef, &record.WrappedKey, &record.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return BranchKeyRecord{}, ErrBranchKeyNotFound
	}
	if err != nil {
		return BranchKeyRecord{}, fmt.Errorf("get active PostgreSQL branch key: %w", err)
	}
	return record, nil
}

func (s *PostgreSQLStore) NextBranchKeyGeneration(ctx context.Context, provider, keyID, scope string) (int64, error) {
	var maximum int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM agentapi_kv_branch_keys
WHERE provider = $1 AND key_id = $2 AND scope = $3`, provider, keyID, scope).Scan(&maximum); err != nil {
		return 0, fmt.Errorf("get next PostgreSQL branch key generation: %w", err)
	}
	return maximum + 1, nil
}

func (s *PostgreSQLStore) CreateActiveBranchKey(ctx context.Context, record BranchKeyRecord) error {
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agentapi_kv_branch_keys
(provider, key_id, scope, generation, kms_key_ref, wrapped_key, status, created_at)
VALUES ($1, $2, $3, $4, $5, $6, 'active', $7)`, record.Provider, record.KeyID, record.Scope,
		record.Generation, record.KMSKeyRef, record.WrappedKey, record.CreatedAt)
	if isPostgreSQLUniqueViolation(err) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("create active PostgreSQL branch key: %w", err)
	}
	return nil
}

func isPostgreSQLUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
