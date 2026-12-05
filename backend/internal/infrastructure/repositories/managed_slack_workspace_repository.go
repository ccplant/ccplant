package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	managedSlackWorkspaceRecordName = "agentapi-managed-slack-workspace"
	managedSlackWorkspaceLabel      = "agentapi.proxy/managed-slack-workspace"
	managedSlackWorkspaceDataKey    = "workspace.json"
)

type managedSlackWorkspaceDocument struct {
	WorkspaceID  string    `json:"workspace_id"`
	RegisteredAt time.Time `json:"registered_at"`
}

// KVStoreManagedSlackWorkspaceRepository stores the Slack-authenticated
// managed/default workspace at the application persistence boundary.
type KVStoreManagedSlackWorkspaceRepository struct {
	store     kvstore.Store
	namespace string
}

func NewKVStoreManagedSlackWorkspaceRepository(store kvstore.Store, namespace string) *KVStoreManagedSlackWorkspaceRepository {
	return &KVStoreManagedSlackWorkspaceRepository{store: store, namespace: namespace}
}

func (r *KVStoreManagedSlackWorkspaceRepository) Get(ctx context.Context) (string, bool, error) {
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, managedSlackWorkspaceRecordName)
	if errors.Is(err, kvstore.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get managed Slack workspace: %w", err)
	}
	workspaceID, err := decodeManagedSlackWorkspace(record)
	return workspaceID, err == nil, err
}

// Register creates the first authenticated workspace and thereafter returns
// that immutable value. Concurrent first writers converge through Create's
// version conflict without allowing the loser to overwrite the winner.
func (r *KVStoreManagedSlackWorkspaceRepository) Register(ctx context.Context, workspaceID string) (string, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	record, err := managedSlackWorkspaceRecord(r.namespace, workspaceID, time.Now().UTC())
	if err != nil {
		return "", err
	}
	if _, err := r.store.Create(ctx, record); err == nil {
		return workspaceID, nil
	} else if !errors.Is(err, kvstore.ErrConflict) {
		return "", fmt.Errorf("create managed Slack workspace: %w", err)
	}
	existing, found, err := r.Get(ctx)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("managed Slack workspace create conflicted without an existing record")
	}
	return existing, nil
}

func managedSlackWorkspaceRecord(namespace, workspaceID string, registeredAt time.Time) (kvstore.Record, error) {
	document, err := json.Marshal(managedSlackWorkspaceDocument{WorkspaceID: workspaceID, RegisteredAt: registeredAt})
	if err != nil {
		return kvstore.Record{}, fmt.Errorf("encode managed Slack workspace: %w", err)
	}
	labels := map[string]string{managedSlackWorkspaceLabel: "true"}
	value, err := json.Marshal(corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: managedSlackWorkspaceRecordName, Namespace: namespace, Labels: labels},
		Data:       map[string]string{managedSlackWorkspaceDataKey: string(document)},
	})
	if err != nil {
		return kvstore.Record{}, fmt.Errorf("encode managed Slack workspace record: %w", err)
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: namespace, Key: managedSlackWorkspaceRecordName, Labels: labels, Value: value}, nil
}

func decodeManagedSlackWorkspace(record kvstore.Record) (string, error) {
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return "", fmt.Errorf("decode managed Slack workspace record: %w", err)
	}
	var document managedSlackWorkspaceDocument
	if err := json.Unmarshal([]byte(object.Data[managedSlackWorkspaceDataKey]), &document); err != nil {
		return "", fmt.Errorf("decode managed Slack workspace: %w", err)
	}
	if strings.TrimSpace(document.WorkspaceID) == "" {
		return "", errors.New("managed Slack workspace record is empty")
	}
	return strings.TrimSpace(document.WorkspaceID), nil
}
