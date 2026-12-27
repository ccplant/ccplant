package slackbot

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type DeliveryWorkerAPI interface {
	DispatchDelivery(context.Context, *entities.Delivery, string) (*entities.Delivery, error)
	ClaimDelivery(context.Context, string) (*entities.Delivery, error)
	CompleteDelivery(context.Context, *entities.Delivery, string) error
	RetryDelivery(context.Context, *entities.Delivery, string, string, time.Duration) error
	FailDelivery(context.Context, *entities.Delivery, string, string) error
	ExecuteAgentDelivery(context.Context, entities.AgentDeliveryPayload) error
}

const deliveryMaxAttempts = 8

type DeliverySlackClient interface {
	PostMessage(context.Context, string, string, string, string) error
	DeliveryBotToken(context.Context, string) (string, error)
}

// DeliveryWorker keeps one long-poll connection to the API and performs only
// claimed outbox side effects. A failure leaves the row durable for retry.
type DeliveryWorker struct {
	api   DeliveryWorkerAPI
	slack DeliverySlackClient
	owner string
}

func NewDeliveryWorker(api DeliveryWorkerAPI, slack DeliverySlackClient, owner string) *DeliveryWorker {
	return &DeliveryWorker{api: api, slack: slack, owner: owner}
}

func (w *DeliveryWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		delivery, err := w.api.ClaimDelivery(ctx, w.owner)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("[DELIVERY_WORKER] claim failed: %v", err)
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
			continue
		}
		if delivery == nil {
			continue
		}
		if err := w.deliver(ctx, delivery); err != nil {
			log.Printf("[DELIVERY_WORKER] delivery failed delivery=%s destination=%s attempt=%d: %v", delivery.ID, delivery.Destination, delivery.Attempts, err)
			if delivery.Attempts >= deliveryMaxAttempts {
				if failErr := w.api.FailDelivery(ctx, delivery, w.owner, err.Error()); failErr != nil && ctx.Err() == nil {
					log.Printf("[DELIVERY_WORKER] failure transition failed delivery=%s: %v", delivery.ID, failErr)
				} else {
					log.Printf("[DELIVERY_WORKER] delivery terminally failed delivery=%s destination=%s attempts=%d", delivery.ID, delivery.Destination, delivery.Attempts)
				}
				continue
			}
			delay := time.Duration(1<<min(delivery.Attempts, 6)) * time.Second
			if retryErr := w.api.RetryDelivery(ctx, delivery, w.owner, err.Error(), delay); retryErr != nil && ctx.Err() == nil {
				log.Printf("[DELIVERY_WORKER] retry transition failed delivery=%s: %v", delivery.ID, retryErr)
			}
			continue
		}
		if err := w.api.CompleteDelivery(ctx, delivery, w.owner); err != nil && ctx.Err() == nil {
			log.Printf("[DELIVERY_WORKER] completion failed delivery=%s: %v", delivery.ID, err)
		}
	}
}

func (w *DeliveryWorker) deliver(ctx context.Context, delivery *entities.Delivery) error {
	var token string
	if delivery.Destination == entities.DeliveryDestinationSlack {
		var err error
		token, err = w.slack.DeliveryBotToken(ctx, delivery.Binding.BotID)
		if err != nil {
			return err
		}
	}
	// Validate after credential resolution, before sending anything externally.
	authorized, err := w.api.DispatchDelivery(ctx, delivery, w.owner)
	if err != nil {
		return err
	}
	if authorized == nil || authorized.ID != delivery.ID || authorized.LeaseGeneration != delivery.LeaseGeneration || authorized.SessionID != delivery.SessionID || authorized.Destination != delivery.Destination || ctx.Err() != nil {
		return fmt.Errorf("delivery authorization expired")
	}
	switch delivery.Destination {
	case entities.DeliveryDestinationAgent:
		var payload entities.AgentDeliveryPayload
		if err := json.Unmarshal(authorized.Payload, &payload); err != nil {
			return fmt.Errorf("decode agent delivery: %w", err)
		}
		if payload.SessionID != delivery.SessionID {
			return fmt.Errorf("delivery session mismatch")
		}
		return w.api.ExecuteAgentDelivery(ctx, payload)
	case entities.DeliveryDestinationSlack:
		var payload entities.SlackDeliveryPayload
		if err := json.Unmarshal(authorized.Payload, &payload); err != nil {
			return fmt.Errorf("decode Slack delivery: %w", err)
		}
		if payload.SessionID != delivery.SessionID || payload.SlackBotID != delivery.Binding.BotID {
			return fmt.Errorf("delivery target mismatch")
		}
		return w.slack.PostMessage(ctx, payload.Channel, payload.ThreadTS, payload.Message, token)
	default:
		return fmt.Errorf("unsupported delivery destination %q", delivery.Destination)
	}
}
