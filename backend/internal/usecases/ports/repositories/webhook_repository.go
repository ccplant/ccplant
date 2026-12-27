package repositories

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// WebhookFilter defines filter criteria for listing webhooks
type WebhookFilter struct {
	// UserID filters by user ID
	UserID string
	// Status filters by webhook status
	Status entities.WebhookStatus
	// Scope filters by resource scope
	Scope entities.ResourceScope
	// TeamID filters by team ID (for team-scoped webhooks)
	TeamID string
	// TeamIDs filters by multiple team IDs (returns webhooks for any of these teams)
	TeamIDs []string
	// Type filters by webhook type
	Type entities.WebhookType
}

// GitHubMatcher defines criteria for finding webhooks that match a GitHub event
type GitHubMatcher struct {
	// Repository is the full repository name (e.g., "owner/repo")
	Repository string
	// EnterpriseURL is the GitHub Enterprise host (empty for github.com)
	EnterpriseURL string
	// Event is the GitHub event type (e.g., "push", "pull_request")
	Event string
}

// WebhookRepository defines the interface for webhook data persistence
type WebhookRepository interface {
	// Create creates a new webhook
	Create(ctx context.Context, webhook *entities.Webhook) error

	// Get retrieves a webhook by ID
	Get(ctx context.Context, id string) (*entities.Webhook, error)

	// List retrieves webhooks matching the filter
	List(ctx context.Context, filter WebhookFilter) ([]*entities.Webhook, error)

	// Update updates an existing webhook
	Update(ctx context.Context, webhook *entities.Webhook) error

	// Delete removes a webhook by ID
	Delete(ctx context.Context, id string) error

	// FindByGitHubRepository finds webhooks that match a GitHub repository
	// This is used during webhook reception to find candidate webhooks
	FindByGitHubRepository(ctx context.Context, matcher GitHubMatcher) ([]*entities.Webhook, error)

	// RecordDelivery records a delivery attempt
	RecordDelivery(ctx context.Context, id string, record *entities.WebhookDeliveryRecord) error
}

// WebhookDeliveryRepository provides durable, cross-replica delivery claims.
// ClaimDelivery returns claimed=false with the existing claim when a provider
// retries the same delivery ID. CompleteDelivery permits exactly one terminal
// transition for a claimed delivery.
type WebhookDeliveryRepository interface {
	ClaimDelivery(ctx context.Context, webhookID, deliveryID string) (*entities.WebhookDeliveryRecord, bool, error)
	CompleteDelivery(ctx context.Context, webhookID string, record *entities.WebhookDeliveryRecord) error
}

// WebhookDispatch is the immutable binding persisted with the delivery claim.
type WebhookDispatch struct {
	ID, Owner, Team, Revision, Purpose, DeliveryID, Digest string
	Scope                                                  entities.ResourceScope
	Kind                                                   entities.WebhookType
}
type webhookDispatchKey struct{}

func BindWebhookDispatch(ctx context.Context, w *entities.Webhook, purpose, id string, body []byte) context.Context {
	d := WebhookDispatch{ID: w.ID(), Owner: w.UserID(), Team: w.TeamID(), Scope: w.Scope(), Kind: w.WebhookType(), Revision: w.Revision(), Purpose: purpose, DeliveryID: id, Digest: fmt.Sprintf("%x", sha256.Sum256(body))}
	return context.WithValue(ctx, webhookDispatchKey{}, d)
}
func WebhookDispatchFor(ctx context.Context, w *entities.Webhook, id string) (WebhookDispatch, bool) {
	d, ok := ctx.Value(webhookDispatchKey{}).(WebhookDispatch)
	return d, ok && ctx.Err() == nil && w.ValidOwner() && d.DeliveryID == id && w.ID() == d.ID && d.Owner == w.UserID() && d.Scope == w.Scope() && d.Team == w.TeamID() && d.Kind == w.WebhookType() && d.Revision == w.Revision() && w.Status() == entities.WebhookStatusActive
}
