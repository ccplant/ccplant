package kvstore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const AuditKeyPrefix = "ccplant-audit-"
const auditKeyRange = "kind = 'secret' AND key >= 'ccplant-audit-' AND key < 'ccplant-audit.'"
const auditPageColumns = "key, version, metadata, owner_scope, value"

var ErrInvalidAuditCursor = errors.New("invalid audit cursor")

// AuditPager reads a bounded page of immutable audit records from application KV.
type AuditPager interface {
	ListAuditPage(context.Context, string, string, int) ([]Record, string, error)
}

type auditPosition struct {
	Time string `json:"t"`
	Key  string `json:"k"`
}

func (p auditPosition) cursor() string {
	body, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(body)
}

func parseAuditPosition(cursor string) (auditPosition, error) {
	var p auditPosition
	if cursor == "" {
		return p, nil
	}
	body, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(body, &p) != nil || p.Time == "" || !strings.HasPrefix(p.Key, AuditKeyPrefix) {
		return auditPosition{}, ErrInvalidAuditCursor
	}
	return p, nil
}

const libSQLAuditTime = "rtrim(updated_at, 'Z')"
const libSQLAuditIndex = "CREATE INDEX IF NOT EXISTS agentapi_kv_audit_order ON agentapi_kv (namespace, " + libSQLAuditTime + " DESC, key DESC) WHERE " + auditKeyRange
const postgresAuditKeyRange = `kind = 'secret' AND key COLLATE "C" >= 'ccplant-audit-' AND key COLLATE "C" < 'ccplant-audit.'`
const postgresAuditIndex = `CREATE INDEX IF NOT EXISTS agentapi_kv_audit_order ON agentapi_kv (namespace, updated_at DESC, key COLLATE "C" DESC) WHERE ` + postgresAuditKeyRange

func (s *LibSQLStore) ListAuditPage(ctx context.Context, namespace, cursor string, limit int) ([]Record, string, error) {
	p, err := parseAuditPosition(cursor)
	if err != nil {
		return nil, "", err
	}
	statement := "SELECT " + auditPageColumns + ", " + libSQLAuditTime + " FROM agentapi_kv WHERE namespace = ? AND " + auditKeyRange
	args := []any{namespace}
	if cursor != "" {
		statement += " AND " + libSQLAuditTime + " <= ? AND (" + libSQLAuditTime + ", key) < (?, ?)"
		args = append(args, p.Time, p.Time, p.Key)
	}
	rows, err := s.db.QueryContext(ctx, statement+" ORDER BY "+libSQLAuditTime+" DESC, key DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	return readAuditPage(rows, namespace, limit, s.validateValueMode)
}

func (s *PostgreSQLStore) ListAuditPage(ctx context.Context, namespace, cursor string, limit int) ([]Record, string, error) {
	p, err := parseAuditPosition(cursor)
	if err != nil {
		return nil, "", err
	}
	statement := "SELECT " + auditPageColumns + ", updated_at FROM agentapi_kv WHERE namespace = $1 AND " + postgresAuditKeyRange
	args := []any{namespace}
	pageLimit := "$2"
	if cursor != "" {
		timestamp, err := time.Parse(time.RFC3339Nano, p.Time)
		if err != nil {
			return nil, "", ErrInvalidAuditCursor
		}
		statement += ` AND (updated_at, key COLLATE "C") < ($2, $3)`
		args = append(args, timestamp, p.Key)
		pageLimit = "$4"
	}
	rows, err := s.db.QueryContext(ctx, statement+` ORDER BY updated_at DESC, key COLLATE "C" DESC LIMIT `+pageLimit, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	return readAuditPage(rows, namespace, limit, s.validateValueMode)
}

func readAuditPage(rows *sql.Rows, namespace string, limit int, validateValue func([]byte) error) ([]Record, string, error) {
	defer func() { _ = rows.Close() }()
	records := make([]Record, 0, limit)
	var position auditPosition
	for rows.Next() {
		if len(records) == limit {
			return records, position.cursor(), nil
		}
		record := Record{Kind: KindSecret, Namespace: namespace}
		var metadata []byte
		if err := rows.Scan(&record.Key, &record.Version, &metadata, &record.OwnerScope, &record.Value, &position.Time); err != nil {
			return nil, "", err
		}
		var err error
		if record.Labels, err = unmarshalRecordMetadata(metadata); err != nil {
			return nil, "", err
		}
		if err := validateValue(record.Value); err != nil {
			return nil, "", err
		}
		position.Key = record.Key
		records = append(records, record)
	}
	return records, "", rows.Err()
}

func (s *KubernetesStore) ListAuditPage(ctx context.Context, namespace, cursor string, limit int) ([]Record, string, error) {
	list, err := s.client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "ccplant.io/audit-kind in (api,executor)",
		Limit:         int64(limit), Continue: cursor,
	})
	if err != nil {
		if apierrors.IsResourceExpired(err) || apierrors.IsBadRequest(err) {
			return nil, "", ErrInvalidAuditCursor
		}
		return nil, "", translateKubernetesError(err)
	}
	records := make([]Record, 0, len(list.Items))
	for i := range list.Items {
		if !strings.HasPrefix(list.Items[i].Name, AuditKeyPrefix) {
			continue
		}
		record, err := secretRecord(&list.Items[i], nil)
		if err != nil {
			return nil, "", err
		}
		records = append(records, record)
	}
	return records, list.Continue, nil
}

func (s *encryptedStore) ListAuditPage(ctx context.Context, namespace, cursor string, limit int) ([]Record, string, error) {
	pager, ok := s.backend.(AuditPager)
	if !ok {
		return nil, "", errors.New("KV backend does not support audit pagination")
	}
	records, next, err := pager.ListAuditPage(ctx, namespace, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	records, err = s.openList(ctx, records)
	return records, next, err
}

func (s *ReplicatedStore) ListAuditPage(ctx context.Context, namespace, cursor string, limit int) ([]Record, string, error) {
	pager, ok := s.primary.(AuditPager)
	if !ok {
		return nil, "", errors.New("primary KV store does not support audit pagination")
	}
	return pager.ListAuditPage(ctx, namespace, cursor, limit)
}
