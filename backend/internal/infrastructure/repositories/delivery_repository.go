package repositories

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	da "github.com/takutakahashi/agentapi-proxy/internal/deliveryauth"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	deliveryLabelResource      = "agentapi.proxy/delivery"
	deliveryLabelStatus        = "agentapi.proxy/delivery-status"
	deliveryLabelDestination   = "agentapi.proxy/delivery-destination"
	deliveryLabelTrace         = "agentapi.proxy/delivery-trace"
	deliveryLabelSession       = "agentapi.proxy/delivery-session"
	deliveryDataKey            = "delivery.json"
	deliveryPrefix             = "agentapi-delivery-"
	deliveryEventLabelResource = "agentapi.proxy/delivery-event"
	deliveryEventLabelTrace    = "agentapi.proxy/delivery-event-trace"
	deliveryEventDataKey       = "event.json"
	deliveryEventPrefix        = "agentapi-delivery-event-"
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

func deliveryLabelHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func appendDeliveryEvent(delivery *entities.Delivery, eventType entities.DeliveryEventType, owner, message string, now time.Time) entities.DeliveryEvent {
	sequence := int64(len(delivery.EventJournal) + 1)
	event := entities.DeliveryEvent{
		ID: fmt.Sprintf("%s-%020d", delivery.ID, sequence), DeliveryID: delivery.ID, TraceID: delivery.TraceID,
		Sequence: sequence, Type: eventType, Status: delivery.Status, Owner: owner,
		LeaseGeneration: delivery.LeaseGeneration, Attempts: delivery.Attempts, Error: message, CreatedAt: now,
	}
	delivery.EventJournal = append(delivery.EventJournal, event)
	return event
}

func (r *DeliveryRepository) Enqueue(ctx context.Context, delivery *entities.Delivery) (*entities.Delivery, bool, error) {
	if delivery == nil || strings.TrimSpace(delivery.IdempotencyKey) == "" || len(delivery.Payload) == 0 {
		return nil, false, errors.New("delivery idempotency key and payload are required")
	}
	if delivery.Destination != entities.DeliveryDestinationAgent && delivery.Destination != entities.DeliveryDestinationSlack {
		return nil, false, errors.New("unsupported delivery destination")
	}
	if !da.Allows[da.Enqueue](ctx, da.EnqueueTarget(delivery)) || !da.Current[da.Enqueue](ctx, delivery) {
		return nil, false, portrepos.ErrDeliveryConflict
	}
	now := time.Now().UTC()
	copy := entities.Delivery{SessionID: delivery.SessionID, Binding: delivery.Binding, TraceID: delivery.TraceID, IdempotencyKey: delivery.IdempotencyKey, Destination: delivery.Destination, Payload: bytes.Clone(delivery.Payload)}
	copy.ID = deliveryID(copy.IdempotencyKey)
	if strings.TrimSpace(copy.TraceID) == "" {
		copy.TraceID = copy.IdempotencyKey
	}
	copy.Status = entities.OutboxDeliveryPending
	copy.AvailableAt = now
	copy.CreatedAt, copy.UpdatedAt = now, now
	event := appendDeliveryEvent(&copy, entities.DeliveryEventQueued, "", "", now)
	record, err := r.encode(&copy, 0)
	if err != nil {
		return nil, false, err
	}
	if err = r.createWithEvent(ctx, record, event); err == nil {
		return &copy, true, nil
	} else if !errors.Is(err, kvstore.ErrConflict) {
		return nil, false, fmt.Errorf("enqueue delivery: %w", err)
	}
	_, existing, err := r.getRecord(ctx, copy.ID)
	if err != nil {
		return nil, false, err
	}
	if existing == nil || existing.ID != copy.ID || existing.IdempotencyKey != copy.IdempotencyKey || existing.TraceID != copy.TraceID || existing.Binding != copy.Binding || existing.SessionID != copy.SessionID || existing.Destination != copy.Destination || !bytes.Equal(existing.Payload, copy.Payload) || !da.Current[da.Enqueue](ctx, existing) {
		return nil, false, portrepos.ErrDeliveryConflict
	}
	return existing, false, nil
}

func (r *DeliveryRepository) ClaimNext(ctx context.Context, owner string, destinations []entities.DeliveryDestination, now time.Time, lease time.Duration) (*entities.Delivery, error) {
	if strings.TrimSpace(owner) == "" || lease <= 0 {
		return nil, errors.New("delivery owner and positive lease are required")
	}
	if !da.Allows[da.Claim](ctx, da.ClaimTarget(owner, destinations)) {
		return nil, portrepos.ErrDeliveryConflict
	}
	allowed := map[entities.DeliveryDestination]bool{}
	for _, destination := range destinations {
		if destination != entities.DeliveryDestinationSlack && destination != entities.DeliveryDestinationAgent {
			return nil, portrepos.ErrDeliveryConflict
		}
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
			if d.Status != entities.OutboxDeliveryPending && d.Status != entities.OutboxDeliveryLeased {
				continue
			}
			if !da.Current[da.Claim](ctx, d) {
				if !da.Allows[da.Claim](ctx, da.ClaimTarget(owner, destinations)) {
					return nil, portrepos.ErrDeliveryConflict
				}
				// Never retarget an old item. Retire it without releasing the payload.
				d.Status = entities.OutboxDeliveryFailed
				d.LeaseOwner, d.LeaseProof, d.LeaseExpiresAt = "", "", time.Time{}
				d.LastError = "delivery assignment revoked"
				d.UpdatedAt = now
				event := appendDeliveryEvent(d, entities.DeliveryEventFailed, "", d.LastError, now)
				row, encodeErr := r.encode(d, candidate.record.Version)
				if encodeErr != nil {
					return nil, encodeErr
				}
				if err := r.updateWithEvent(ctx, row, event); err != nil && !errors.Is(err, kvstore.ErrConflict) {
					return nil, err
				}
				continue
			}
			eligible = true
			d.LeaseProof = uuid.NewString()
			d.Dispatched = false
			d.Status = entities.OutboxDeliveryLeased
			d.LeaseOwner = owner
			d.LeaseGeneration++
			d.LeaseExpiresAt = now.Add(lease)
			d.Attempts++
			d.UpdatedAt = now
			event := appendDeliveryEvent(d, entities.DeliveryEventClaimed, owner, "", now)
			record, err := r.encode(d, candidate.record.Version)
			if err != nil {
				return nil, err
			}
			if err = r.updateWithEvent(ctx, record, event); errors.Is(err, kvstore.ErrConflict) {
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
	return r.transition(ctx, id, owner, generation, entities.DeliveryEventDelivered, now, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryDelivered
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = ""
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) Retry(ctx context.Context, id, owner string, generation int64, message string, availableAt, now time.Time) error {
	return r.transition(ctx, id, owner, generation, entities.DeliveryEventRetryScheduled, now, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryPending
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = message
		d.AvailableAt = availableAt
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) Fail(ctx context.Context, id, owner string, generation int64, message string, now time.Time) error {
	return r.transition(ctx, id, owner, generation, entities.DeliveryEventFailed, now, func(d *entities.Delivery) {
		d.Status = entities.OutboxDeliveryFailed
		d.LeaseOwner = ""
		d.LeaseExpiresAt = time.Time{}
		d.LastError = message
		d.UpdatedAt = now
	})
}

func (r *DeliveryRepository) transition(ctx context.Context, id, owner string, generation int64, eventType entities.DeliveryEventType, now time.Time, mutate func(*entities.Delivery)) error {
	for attempt := 0; attempt < 5; attempt++ {
		record, d, err := r.getRecord(ctx, id)
		if err != nil {
			return err
		}
		if d == nil || d.Status != entities.OutboxDeliveryLeased || d.LeaseOwner != owner || d.LeaseGeneration != generation {
			return portrepos.ErrDeliveryConflict
		}
		if !d.LeaseExpiresAt.After(now) {
			return portrepos.ErrDeliveryConflict
		}
		var allowed bool
		switch eventType {
		case entities.DeliveryEventDelivered:
			allowed = da.Lease[da.Complete](ctx, d) && d.Dispatched
		case entities.DeliveryEventRetryScheduled:
			allowed = da.Lease[da.Retry](ctx, d)
		case entities.DeliveryEventFailed:
			allowed = da.Lease[da.Fail](ctx, d)
		}
		if !allowed {
			return portrepos.ErrDeliveryConflict
		}
		d.LeaseProof = ""
		mutate(d)
		event := appendDeliveryEvent(d, eventType, owner, d.LastError, now)
		updated, err := r.encode(d, record.Version)
		if err != nil {
			return err
		}
		if err = r.updateWithEvent(ctx, updated, event); errors.Is(err, kvstore.ErrConflict) {
			continue
		}
		return err
	}
	return portrepos.ErrDeliveryConflict
}

func (r *DeliveryRepository) Get(ctx context.Context, id string) (*entities.Delivery, error) {
	if !da.Allows[da.Read](ctx, da.Target{ID: id}) {
		return nil, portrepos.ErrDeliveryConflict
	}
	_, delivery, err := r.getRecord(ctx, id)
	if delivery != nil && !da.Current[da.Read](ctx, delivery) {
		return nil, portrepos.ErrDeliveryConflict
	}
	return delivery, err
}

func (r *DeliveryRepository) Trace(ctx context.Context, traceID string) (*entities.DeliveryTrace, error) {
	if !da.Allows[da.Trace](ctx, da.Target{ID: traceID}) {
		return nil, portrepos.ErrDeliveryConflict
	}
	if strings.TrimSpace(traceID) == "" {
		return nil, errors.New("delivery trace ID is required")
	}
	records, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace,
		LabelSelector: deliveryLabelResource + "=true," + deliveryLabelTrace + "=" + deliveryLabelHash(traceID)})
	if err != nil {
		return nil, fmt.Errorf("list delivery trace: %w", err)
	}
	deliveries := make([]*entities.Delivery, 0, len(records))
	journalByID := map[string]entities.DeliveryEvent{}
	for _, record := range records {
		delivery, err := decodeDelivery(record)
		if err != nil {
			return nil, err
		}
		if delivery.TraceID != traceID || !da.Current[da.Trace](ctx, delivery) {
			continue
		}
		deliveries = append(deliveries, delivery)
		for i, event := range delivery.EventJournal {
			if event.TraceID != traceID || event.DeliveryID != delivery.ID || event.Sequence != int64(i+1) || event.ID != fmt.Sprintf("%s-%020d", delivery.ID, i+1) {
				return nil, portrepos.ErrDeliveryConflict
			}
			journalByID[event.ID] = event
		}
	}
	eventRecords, err := r.store.List(ctx, kvstore.Query{Kind: kvstore.KindConfigMap, Namespace: r.namespace,
		LabelSelector: deliveryEventLabelResource + "=true," + deliveryEventLabelTrace + "=" + deliveryLabelHash(traceID)})
	if err != nil {
		return nil, fmt.Errorf("list delivery trace events: %w", err)
	}
	projectedByID := map[string]entities.DeliveryEvent{}
	for _, record := range eventRecords {
		event, err := decodeDeliveryEvent(record)
		if err != nil {
			return nil, err
		}
		if expected, ok := journalByID[event.ID]; ok && expected == event && record.Key == deliveryEventPrefix+event.ID {
			projectedByID[event.ID] = event
		}
	}
	sort.Slice(deliveries, func(i, j int) bool { return deliveries[i].CreatedAt.Before(deliveries[j].CreatedAt) })
	events := make([]entities.DeliveryEvent, 0, len(journalByID))
	for _, event := range journalByID {
		events = append(events, event)
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].CreatedAt.Equal(events[j].CreatedAt) {
			if events[i].DeliveryID == events[j].DeliveryID {
				return events[i].Sequence < events[j].Sequence
			}
			return events[i].DeliveryID < events[j].DeliveryID
		}
		return events[i].CreatedAt.Before(events[j].CreatedAt)
	})
	projectionComplete := len(journalByID) == len(projectedByID)
	if projectionComplete {
		for id, journalEvent := range journalByID {
			projectedEvent, ok := projectedByID[id]
			if !ok || projectedEvent != journalEvent {
				projectionComplete = false
				break
			}
		}
	}
	return &entities.DeliveryTrace{TraceID: traceID, Deliveries: deliveries, Events: events,
		JournalEventCount: len(journalByID), ProjectedEventCount: len(projectedByID), ProjectionComplete: projectionComplete}, nil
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

func (r *DeliveryRepository) createWithEvent(ctx context.Context, deliveryRecord kvstore.Record, event entities.DeliveryEvent) error {
	eventRecord, err := r.encodeEvent(event)
	if err != nil {
		return err
	}
	if mutator, ok := r.store.(kvstore.AtomicMutator); ok {
		_, err = mutator.ApplyAtomically(ctx, []kvstore.Mutation{
			{Type: kvstore.MutationCreate, Record: deliveryRecord},
			{Type: kvstore.MutationCreate, Record: eventRecord},
		})
		return err
	}
	if _, err = r.store.Create(ctx, deliveryRecord); err != nil {
		return err
	}
	// The journal in deliveryRecord is authoritative on non-transactional
	// backends. The event row is a query projection and can never make an
	// already-durable enqueue fail.
	_, _ = r.store.Create(ctx, eventRecord)
	return nil
}

func (r *DeliveryRepository) updateWithEvent(ctx context.Context, deliveryRecord kvstore.Record, event entities.DeliveryEvent) error {
	eventRecord, err := r.encodeEvent(event)
	if err != nil {
		return err
	}
	if mutator, ok := r.store.(kvstore.AtomicMutator); ok {
		_, err = mutator.ApplyAtomically(ctx, []kvstore.Mutation{
			{Type: kvstore.MutationUpdate, Record: deliveryRecord},
			{Type: kvstore.MutationCreate, Record: eventRecord},
		})
		return err
	}
	if _, err = r.store.Update(ctx, deliveryRecord); err != nil {
		return err
	}
	_, _ = r.store.Create(ctx, eventRecord)
	return nil
}

func (r *DeliveryRepository) encode(delivery *entities.Delivery, version int64) (kvstore.Record, error) {
	raw, err := json.Marshal(delivery)
	if err != nil {
		return kvstore.Record{}, err
	}
	name := deliveryPrefix + delivery.ID
	labels := map[string]string{deliveryLabelResource: "true", deliveryLabelStatus: string(delivery.Status), deliveryLabelDestination: string(delivery.Destination),
		deliveryLabelTrace: deliveryLabelHash(delivery.TraceID), deliveryLabelSession: deliveryLabelHash(delivery.SessionID)}
	value, err := json.Marshal(corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels}, Data: map[string]string{deliveryDataKey: string(raw)}})
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: name, Labels: labels, Value: value, Version: version}, nil
}

func (r *DeliveryRepository) encodeEvent(event entities.DeliveryEvent) (kvstore.Record, error) {
	raw, err := json.Marshal(event)
	if err != nil {
		return kvstore.Record{}, err
	}
	name := deliveryEventPrefix + event.ID
	labels := map[string]string{deliveryEventLabelResource: "true", deliveryEventLabelTrace: deliveryLabelHash(event.TraceID)}
	value, err := json.Marshal(corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels}, Data: map[string]string{deliveryEventDataKey: string(raw)}})
	if err != nil {
		return kvstore.Record{}, err
	}
	return kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: name, Labels: labels, Value: value}, nil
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
	if delivery.ID != deliveryID(delivery.IdempotencyKey) || record.Key != deliveryPrefix+delivery.ID {
		return nil, portrepos.ErrDeliveryConflict
	}
	return &delivery, nil
}

func decodeDeliveryEvent(record kvstore.Record) (entities.DeliveryEvent, error) {
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return entities.DeliveryEvent{}, fmt.Errorf("decode delivery event record: %w", err)
	}
	var event entities.DeliveryEvent
	if err := json.Unmarshal([]byte(object.Data[deliveryEventDataKey]), &event); err != nil {
		return entities.DeliveryEvent{}, fmt.Errorf("decode delivery event: %w", err)
	}
	return event, nil
}

// Dispatch consumes a single lease generation immediately before the side effect.
func (r *DeliveryRepository) Dispatch(ctx context.Context, id string, now time.Time) (*entities.Delivery, error) {
	record, d, err := r.getRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Dispatched || d.Status != entities.OutboxDeliveryLeased || !d.LeaseExpiresAt.After(now) || !da.Lease[da.Dispatch](ctx, d) {
		return nil, portrepos.ErrDeliveryConflict
	}
	d.Dispatched = true
	row, err := r.encode(d, record.Version)
	if err != nil {
		return nil, err
	}
	if _, err = r.store.Update(ctx, row); err != nil {
		return nil, portrepos.ErrDeliveryConflict
	}
	return d, nil
}
