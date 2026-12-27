package entities

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

type DeliveryEventType string

const (
	DeliveryEventQueued         DeliveryEventType = "queued"
	DeliveryEventClaimed        DeliveryEventType = "claimed"
	DeliveryEventRetryScheduled DeliveryEventType = "retry_scheduled"
	DeliveryEventDelivered      DeliveryEventType = "delivered"
	DeliveryEventFailed         DeliveryEventType = "failed"
)

// DeliveryEvent is an immutable observation of one accepted delivery state
// transition. Sequence is scoped to a delivery and is assigned while the
// delivery record is version-checked, so fast transitions cannot disappear
// between E2E polling intervals.
type DeliveryEvent struct {
	ID              string               `json:"id"`
	DeliveryID      string               `json:"delivery_id"`
	TraceID         string               `json:"trace_id"`
	Sequence        int64                `json:"sequence"`
	Type            DeliveryEventType    `json:"type"`
	Status          OutboxDeliveryStatus `json:"status"`
	Owner           string               `json:"owner,omitempty"`
	LeaseGeneration int64                `json:"lease_generation"`
	Attempts        int                  `json:"attempts"`
	Error           string               `json:"error,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
}

// DeliveryTrace is the storage observation for one caller-provided trace ID.
// Events is the authoritative journal timeline. ProjectionComplete proves the
// dedicated event table contains exactly the same immutable events.
type DeliveryTrace struct {
	TraceID             string          `json:"trace_id"`
	Deliveries          []*Delivery     `json:"-"`
	Events              []DeliveryEvent `json:"events"`
	JournalEventCount   int             `json:"journal_event_count"`
	ProjectedEventCount int             `json:"projected_event_count"`
	ProjectionComplete  bool            `json:"event_projection_complete"`
}

// Delivery is one durable outbox item. Payload is destination-specific JSON;
// credentials are never persisted in it.
type DeliveryBinding struct {
	BotRevision                                                    string
	BotID, Channel, ThreadTS, WorkspaceID, MemberID, ReplyMemberID string
	Owner, Team                                                    string
	Scope                                                          ResourceScope
	BotVersion, BotCreated, SessionStarted, SettingsVersion        int64
	Purpose                                                        DeliveryDestination
	Digest                                                         string
}

type Delivery struct {
	Binding         DeliveryBinding      `json:"binding"`
	ID              string               `json:"id"`
	TraceID         string               `json:"trace_id"`
	SessionID       string               `json:"session_id"`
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
	// EventJournal is the authoritative append-only timeline. It lives in the
	// same versioned record as Status, making every accepted transition and its
	// observation atomic even on storage backends without multi-object writes.
	EventJournal []DeliveryEvent `json:"event_journal"`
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

// DeliveryDigest covers the immutable request, excluding mutable lease state.
func (d *Delivery) DeliveryDigest() string {
	b := d.Binding
	b.Digest = ""
	data, err := json.Marshal([]any{d.SessionID, d.Destination, d.IdempotencyKey, d.TraceID, b, d.Payload})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
