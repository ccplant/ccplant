package entities

import (
	"encoding/json"
	"time"
)

type DeliveryDestination string

const (
	DeliveryDestinationAgent DeliveryDestination = "agent"
	DeliveryDestinationSlack DeliveryDestination = "slack"
)

type OutboxDeliveryStatus string

const (
	OutboxDeliveryPending   OutboxDeliveryStatus = "pending"
	OutboxDeliveryLeased    OutboxDeliveryStatus = "leased"
	OutboxDeliveryDelivered OutboxDeliveryStatus = "delivered"
	OutboxDeliveryFailed    OutboxDeliveryStatus = "failed"
)

// Delivery is one durable outbox item. Payload is destination-specific JSON;
// credentials are never persisted in it.
type Delivery struct {
	ID              string               `json:"id"`
	IdempotencyKey  string               `json:"idempotency_key"`
	Destination     DeliveryDestination  `json:"destination"`
	Payload         json.RawMessage      `json:"payload"`
	Status          OutboxDeliveryStatus `json:"status"`
	Attempts        int                  `json:"attempts"`
	AvailableAt     time.Time            `json:"available_at"`
	LeaseOwner      string               `json:"lease_owner,omitempty"`
	LeaseGeneration int64                `json:"lease_generation"`
	LeaseExpiresAt  time.Time            `json:"lease_expires_at,omitempty"`
	LastError       string               `json:"last_error,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
	UpdatedAt       time.Time            `json:"updated_at"`
}

type AgentDeliveryPayload struct {
	SessionID  string            `json:"session_id"`
	Message    string            `json:"message"`
	StopFirst  bool              `json:"stop_first"`
	Assignment map[string]string `json:"assignment"`
}

type SlackDeliveryPayload struct {
	SessionID  string `json:"session_id"`
	SlackBotID string `json:"slackbot_id"`
	Channel    string `json:"channel"`
	ThreadTS   string `json:"thread_ts"`
	Cursor     string `json:"cursor"`
	Message    string `json:"message"`
}
