package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	deliveryLabelResource    = "agentapi.proxy/delivery"
	deliveryLabelStatus      = "agentapi.proxy/delivery-status"
	deliveryLabelDestination = "agentapi.proxy/delivery-destination"
	deliveryDataKey          = "delivery.json"
	deliveryPrefix           = "agentapi-delivery-"
)

type DeliveryRepository struct {
	store     kvstore.Store
	namespace string
}

var _ portrepos.DeliveryRepository = (*DeliveryRepository)(nil)

func NewDeliveryRepository(store kvstore.Store, namespace string) *DeliveryRepository {
	return &DeliveryRepository{store: store, namespace: namespace}
}

func deliveryID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte(idempotencyKey))
	return hex.EncodeToString(sum[:16])
}

func (r *DeliveryRepository) Enqueue(ctx context.Context, delivery *entities.Delivery) (*entities.Delivery, bool, error) {
	if delivery == nil || strings.TrimSpace(delivery.IdempotencyKey) == "" || len(delivery.Payload) == 0 {
		return nil, false, errors.New("delivery idempotency key and payload are required")
	}
	if delivery.Destination != entities.DeliveryDestinationAgent && delivery.Destination != entities.DeliveryDestinationSlack {
		return nil, false, errors.New("unsupported delivery destination")
	}
	now := time.Now().UTC()
	copy := *delivery
	copy.ID = deliveryID(copy.IdempotencyKey)
	copy.Status = entities.OutboxDeliveryPending
	copy.AvailableAt = now
	copy.CreatedAt, copy.UpdatedAt = now, now
	record, err := r.encode(&copy, 0)
	if err != nil {
		return nil, false, err
	}
	if _, err = r.store.Create(ctx, record); err == nil {
		return &copy, true, nil
	} else if !errors.Is(err, kvstore.ErrConflict) {
		return nil, false, fmt.Errorf("enqueue delivery: %w", err)
	}
	existing, err := r.Get(ctx, copy.ID)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (r *DeliveryRepository) ClaimNext(ctx context.Context, owner string, destinations []entities.DeliveryDestination, now time.Time, lease time.Duration) (*entities.Delivery, error) {
	if strings.TrimSpace(owner) == "" || lease <= 0 {
		return nil, errors.New("delivery owner and positive lease are required")
	}
	allowed := map[entities.DeliveryDestination]bool{}
	for _, destination := range destinations {
		allowed[destination] = true
	}
	for attempt := 0; attempt < 8; attempt++ {
		candidates, err := r.claimCandidates(ctx)
		if err != nil {
			return nil, err
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].delivery.CreatedAt.Equal(candidates[j].delivery.CreatedAt) {
				return candidates[i].delivery.ID < candidates[j].delivery.ID
			}
			return candidates[i].delivery.CreatedAt.Before(candidates[j].delivery.CreatedAt)
		})
		eligible := false
		conflicted := false
		for _, candidate := range candidates {
			d := candidate.delivery
			if len(allowed) > 0 && !allowed[d.Destination] || d.AvailableAt.After(now) {
				continue
			}
			if d.Status == entities.OutboxDeliveryLeased && d.LeaseExpiresAt.After(now) {
				continue
			}
			eligible = true
			d.Status = entities.OutboxDeliveryLeased
			d.LeaseOwner = owner
			d.LeaseGeneration++
			d.LeaseExpiresAt = now.Add(lease)
			d.Attempts++
			d.UpdatedAt = now
			record, err := r.encode(d, candidate.record.Version)
			if err != nil {
				return nil, err
			}
			if _, err = r.store.Update(ctx, record); errors.Is(err, kvstore.ErrConflict) {
				conflicted = true
				break
			} else if err != nil {
				return nil, fmt.Errorf("claim delivery: %w", err)
			}
			return d, nil
		}
		if !eligible {
			return nil, nil
		}
		if !conflicted {
			return nil, nil
		}
	}
	return nil, portrepos.ErrDeliveryConflict
}

func (r *DeliveryRepository) Complete(ctx context.Context, id, owner string, generation int64, now time.Time) error {
	return r.transition(ctx, id, owner, generation, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryDelivered
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = ""
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) Retry(ctx context.Context, id, owner string, generation int64, message string, availableAt, now time.Time) error {
	return r.transition(ctx, id, owner, generation, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryPending
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = message
		d.AvailableAt = availableAt
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) Fail(ctx context.Context, id, owner string, generation int64, message string, now time.Time) error {
	return r.transition(ctx, id, owner, generation, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryFailed
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = message
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) transition(ctx context.Context, id, owner string, generation int64, mutate func(*entities.Delivery)) error {
	for attempt := 0; attempt < 5; attempt++ {
		record, d, err := r.getRecord(ctx, id)
		if err != nil {
			return err
		}
		if d == nil || d.Status != entities.OutboxDeliveryLeased || d.LeaseOwner != owner || d.LeaseGeneration != generation {
			return portrepos.ErrDeliveryConflict
		}
		mutate(d)
		updated, err := r.encode(d, record.Version)
		if err != nil {
			return err
		}
		if _, err = r.store.Update(ctx, updated); errors.Is(err, kvstore.ErrConflict) {
			continue
		}
		return err
	}
	return portrepos.ErrDeliveryConflict
}

func (r *DeliveryRepository) Get(ctx context.Context, id string) (*entities.Delivery, error) {
	_, delivery, err := r.getRecord(ctx, id)
	return delivery, err
}

type deliveryCandidate struct {
	record   kvstore.Record
	delivery *entities.Delivery
}

func (r *DeliveryRepository) claimCandidates(ctx context.Context) ([]deliveryCandidate, error) {
	result := []deliveryCandidate{}
	for _, status := range []entities.OutboxDeliveryStatus{entities.OutboxDeliveryPending, entities.OutboxDeliveryLeased} {
		records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace,
			KeyPrefix: deliveryPrefix, LabelSelector: deliveryLabelResource + "=true," + deliveryLabelStatus + "=" + string(status)})
		if err != nil {
			return nil, fmt.Errorf("list %s deliveries: %w", status, err)
		}
		for _, record := range records {
			delivery, err := decodeDelivery(record)
			if err != nil {
				return nil, err
			}
			result = append(result, deliveryCandidate{record: record, delivery: delivery})
		}
	}
	return result, nil
}

func (r *DeliveryRepository) getRecord(ctx context.Context, id string) (kvstore.Record, *entities.Delivery, error) {
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, deliveryPrefix+id)
	if errors.Is(err, kvstore.ErrNotFound) {
		return kvstore.Record{}, nil, nil
	}
	if err != nil {
		return kvstore.Record{}, nil, err
	}
	delivery, err := decodeDelivery(record)
	return record, delivery, err
}

func (r *DeliveryRepository) encode(delivery *entities.Delivery, version int64) (kvstore.Record, error) {
	raw, err := json.Marshal(delivery)
	if err != nil {
		return kvstore.Record{}, err
	}
	name := deliveryPrefix + delivery.ID
	labels := map[string]string{deliveryLabelResource: "true", deliveryLabelStatus: string(delivery.Status), deliveryLabelDestination: string(delivery.Destination)}
	value, err := json.Marshal(corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels}, Data: map[string]string{deliveryDataKey: string(raw)}})
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: name, Labels: labels, Value: value, Version: version}, nil
}

func decodeDelivery(record kvstore.Record) (*entities.Delivery, error) {
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return nil, fmt.Errorf("decode delivery record: %w", err)
	}
	var delivery entities.Delivery
	if err := json.Unmarshal([]byte(object.Data[deliveryDataKey]), &delivery); err != nil {
		return nil, fmt.Errorf("decode delivery: %w", err)
	}
	return &delivery, nil
}
