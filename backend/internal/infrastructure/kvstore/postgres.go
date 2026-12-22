package kvstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"k8s.io/apimachinery/pkg/labels"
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
		`CREATE INDEX IF NOT EXISTS agentapi_kv_owner_scope_lookup ON agentapi_records (owner_scope, kind, namespace)`,
		postgresAuditIndex,
		`DROP INDEX IF EXISTS agentapi_kv_audit_order`,
		`CREATE INDEX IF NOT EXISTS agentapi_kv_metadata_lookup ON agentapi_records USING GIN (metadata jsonb_path_ops)`,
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
	if err := s.validateValueMode(record.Value); err != nil {
		return Record{}, err
	}
	metadata, err := marshalRecordMetadata(record.Labels)
	if err != nil {
		return Record{}, err
	}
	record.OwnerScope = ownerScopeForRecord(record)
	result, err := s.db.ExecContext(ctx, `UPDATE agentapi_records SET version = version + 1,
metadata = $1, owner_scope = $2, value = $3, updated_at = $4
WHERE kind = $5 AND namespace = $6 AND key = $7 AND version = $8`, string(metadata), record.OwnerScope,
		record.Value, time.Now().UTC(), record.Kind, record.Namespace, record.Key, record.Version)
	if err != nil {
		return Record{}, fmt.Errorf("update PostgreSQL KV record: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Record{}, fmt.Errorf("read PostgreSQL KV update result: %w", err)
	}
	if affected != 1 {
		return Record{}, ErrConflict
	}
	record.Version++
	return record, nil
}

func (s *PostgreSQLStore) Get(ctx context.Context, kind Kind, namespace, key string) (Record, error) {
	record := Record{Kind: kind, Namespace: namespace, Key: key}
	var metadata []byte
	err := s.db.QueryRowContext(ctx, `SELECT version, metadata, owner_scope, value FROM agentapi_records
WHERE kind = $1 AND namespace = $2 AND key = $3`, kind, namespace, key).
		Scan(&record.Version, &metadata, &record.OwnerScope, &record.Value)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("get PostgreSQL KV record: %w", err)
	}
	return s.decode(record, metadata)
}

func (s *PostgreSQLStore) Delete(ctx context.Context, kind Kind, namespace, key string, version int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM agentapi_records
WHERE kind = $1 AND namespace = $2 AND key = $3 AND version = $4`, kind, namespace, key, version)
	if err != nil {
		return fmt.Errorf("delete PostgreSQL KV record: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read PostgreSQL KV delete result: %w", err)
	}
	if affected == 1 {
		return nil
	}
	if _, err := s.Get(ctx, kind, namespace, key); errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	return ErrConflict
}

func (s *PostgreSQLStore) List(ctx context.Context, query Query) ([]Record, error) {
	if err := ValidateListQuery(query); err != nil {
		return nil, err
	}
	return s.list(ctx, query.Kind, query.Namespace, query.KeyPrefix, query.LabelSelector)
}

func (s *PostgreSQLStore) Scan(ctx context.Context, query ScanQuery) ([]Record, error) {
	return s.list(ctx, query.Kind, query.Namespace, "", "")
}

func (s *PostgreSQLStore) list(ctx context.Context, kind Kind, namespace, keyPrefix, labelSelector string) ([]Record, error) {
	selector, err := labels.Parse(labelSelector)
	if err != nil {
		return nil, fmt.Errorf("parse label selector: %w", err)
	}
	statement := `SELECT key, version, metadata, owner_scope, value FROM agentapi_records WHERE kind = $1 AND namespace = $2`
	args := []any{kind, namespace}
	if keyPrefix != "" {
		if upper, ok := stringPrefixUpperBound(keyPrefix); ok {
			statement += ` AND key >= $3 AND key < $4`
			args = append(args, keyPrefix, upper)
		} else {
			statement += ` AND left(key, char_length($3)) = $3`
			args = append(args, keyPrefix)
		}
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
		switch mutation.Type {
		case MutationCreate:
			updated[i], err = s.createTx(ctx, tx, record)
		case MutationUpdate:
			updated[i], err = s.updateTx(ctx, tx, record)
		case MutationDelete:
			updated[i], err = s.deleteTx(ctx, tx, record)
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

func (s *PostgreSQLStore) createTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	metadata, err := marshalRecordMetadata(record.Labels)
	if err != nil {
		return Record{}, err
	}
	record.OwnerScope = ownerScopeForRecord(record)
	record.Version = 1
	// Partition-local uniqueness cannot reject the same identity in another
	// partition. Serialize creates for this identity before checking the parent.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(
hashtextextended(jsonb_build_array($1::text, $2::text, $3::text)::text, 0))`,
		record.Kind, record.Namespace, record.Key); err != nil {
		return Record{}, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO agentapi_records
(kind, namespace, key, version, metadata, owner_scope, value, updated_at, resource_table)
SELECT $1, $2, $3, 1, $4, $5, $6, $7, $8
WHERE NOT EXISTS (SELECT FROM agentapi_records WHERE kind = $1 AND namespace = $2 AND key = $3)`,
		record.Kind, record.Namespace, record.Key, string(metadata), record.OwnerScope,
		record.Value, time.Now().UTC(), postgresPartitionForRecord(record))
	if isPostgreSQLUniqueViolation(err) {
		return Record{}, ErrConflict
	}
	if err != nil {
		return Record{}, fmt.Errorf("atomic PostgreSQL KV create: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Record{}, err
	}
	if affected != 1 {
		return Record{}, ErrConflict
	}
	return record, nil
}

func (s *PostgreSQLStore) updateTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	metadata, err := marshalRecordMetadata(record.Labels)
	if err != nil {
		return Record{}, err
	}
	record.OwnerScope = ownerScopeForRecord(record)
	result, err := tx.ExecContext(ctx, `UPDATE agentapi_records SET version = version + 1,
metadata = $1, owner_scope = $2, value = $3, updated_at = $4
WHERE kind = $5 AND namespace = $6 AND key = $7 AND version = $8`, string(metadata), record.OwnerScope,
		record.Value, time.Now().UTC(), record.Kind, record.Namespace, record.Key, record.Version)
	if err != nil {
		return Record{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Record{}, err
	}
	if affected != 1 {
		return Record{}, ErrConflict
	}
	record.Version++
	return record, nil
}

func (s *PostgreSQLStore) deleteTx(ctx context.Context, tx *sql.Tx, record Record) (Record, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM agentapi_records
WHERE kind = $1 AND namespace = $2 AND key = $3 AND version = $4`, record.Kind, record.Namespace, record.Key, record.Version)
	if err != nil {
		return Record{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Record{}, err
	}
	if affected != 1 {
		return Record{}, ErrConflict
	}
	return record, nil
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
