package repositories

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"k8s.io/client-go/kubernetes/fake"
)

func TestWebhookDeliveryClaimIsExclusiveAndTerminalIsImmutable(t *testing.T) {
	ctx := sandboxTestRequest(t)
	repo := NewKubernetesWebhookRepository(fake.NewSimpleClientset(), "default")
	webhook := entities.NewWebhook("webhook-id", "webhook", "alice", entities.WebhookTypeGitHub)
	webhook.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "trigger")})
	g, ok := auth.IssueWebhook[auth.WebhookCreate](ctx, webhook.ID(), webhook)
	if !ok {
		t.Fatal("create")
	}
	if err := repo.Create(g.Bind(ctx), webhook); err != nil {
		t.Fatal(err)
	}

	ctx = ports.BindWebhookDispatch(ctx, webhook, "github:push", "delivery-1", nil)
	var claimed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, won, err := repo.ClaimDelivery(ctx, webhook.ID(), "delivery-1")
			if err != nil {
				t.Errorf("ClaimDelivery() error = %v", err)
			}
			if won {
				claimed.Add(1)
			}
		}()
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("claim winners = %d, want 1", claimed.Load())
	}

	processed := entities.NewWebhookDeliveryRecord("delivery-1", entities.DeliveryStatusProcessed)
	processed.SetSessionID("session-1")
	if err := repo.CompleteDelivery(ctx, webhook.ID(), processed); err != nil {
		t.Fatal(err)
	}
	if err := repo.CompleteDelivery(ctx, webhook.ID(), processed); err != nil {
		t.Fatalf("same completion must be idempotent: %v", err)
	}
	failed := entities.NewWebhookDeliveryRecord("delivery-1", entities.DeliveryStatusFailed)
	if err := repo.CompleteDelivery(ctx, webhook.ID(), failed); err == nil {
		t.Fatal("conflicting terminal completion succeeded")
	}
	restored, err := repo.Get(ctx, webhook.ID())
	if err != nil {
		t.Fatal(err)
	}
	if restored.DeliveryCount() != 1 || restored.LastDelivery().Status() != entities.DeliveryStatusProcessed {
		t.Fatalf("delivery metadata = count %d status %v", restored.DeliveryCount(), restored.LastDelivery())
	}
}

func TestWebhookJSONToEntityRestoresPersistedMetadata(t *testing.T) {
	createdAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	updatedAt := createdAt.Add(2 * time.Hour)
	receivedAt := createdAt.Add(time.Hour)
	repo := &KubernetesWebhookRepository{}

	webhook := repo.jsonToEntity(&webhookJSON{
		ID:            "webhook-id",
		Name:          "webhook",
		UserID:        "user-id",
		Type:          entities.WebhookTypeGitHub,
		Status:        entities.WebhookStatusActive,
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
		DeliveryCount: 7,
		LastDelivery: &webhookDeliveryRecordJSON{
			ID:         "delivery-id",
			Status:     entities.DeliveryStatusProcessed,
			ReceivedAt: receivedAt,
		},
	})

	if !webhook.CreatedAt().Equal(createdAt) {
		t.Fatalf("CreatedAt() = %v, want %v", webhook.CreatedAt(), createdAt)
	}
	if !webhook.UpdatedAt().Equal(updatedAt) {
		t.Fatalf("UpdatedAt() = %v, want %v", webhook.UpdatedAt(), updatedAt)
	}
	if webhook.DeliveryCount() != 7 {
		t.Fatalf("DeliveryCount() = %d, want 7", webhook.DeliveryCount())
	}
	webhook.IncrementDeliveryCount()
	if webhook.DeliveryCount() != 8 {
		t.Fatalf("DeliveryCount() after increment = %d, want 8", webhook.DeliveryCount())
	}
	if webhook.LastDelivery() == nil || !webhook.LastDelivery().ReceivedAt().Equal(receivedAt) {
		t.Fatalf("LastDelivery().ReceivedAt() = %v, want %v", webhook.LastDelivery(), receivedAt)
	}
}

func TestWebhookPersistenceRoundTripPreservesMetadata(t *testing.T) {
	createdAt := time.Date(2026, time.February, 3, 4, 5, 6, 0, time.UTC)
	updatedAt := createdAt.Add(2 * time.Hour)
	receivedAt := createdAt.Add(time.Hour)
	webhook := entities.NewWebhook("webhook-id", "webhook", "user-id", entities.WebhookTypeGitHub)
	webhook.SetCreatedAt(createdAt)
	webhook.SetDeliveryCount(3)
	record := entities.NewWebhookDeliveryRecord("delivery-id", entities.DeliveryStatusProcessed)
	record.SetReceivedAt(receivedAt)
	webhook.SetLastDelivery(record)
	webhook.SetUpdatedAt(updatedAt)
	repo := &KubernetesWebhookRepository{}

	restored := repo.jsonToEntity(repo.entityToJSON(webhook))

	if !restored.CreatedAt().Equal(createdAt) || !restored.UpdatedAt().Equal(updatedAt) {
		t.Fatalf("restored timestamps = (%v, %v), want (%v, %v)", restored.CreatedAt(), restored.UpdatedAt(), createdAt, updatedAt)
	}
	if restored.DeliveryCount() != 3 {
		t.Fatalf("restored DeliveryCount() = %d, want 3", restored.DeliveryCount())
	}
	if restored.LastDelivery() == nil || !restored.LastDelivery().ReceivedAt().Equal(receivedAt) {
		t.Fatalf("restored LastDelivery() = %#v", restored.LastDelivery())
	}
}

func TestNormalizeEnterpriseURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "hostname only",
			input:    "github.enterprise.com",
			expected: "github.enterprise.com",
		},
		{
			name:     "https URL",
			input:    "https://github.enterprise.com",
			expected: "github.enterprise.com",
		},
		{
			name:     "http URL",
			input:    "http://github.enterprise.com",
			expected: "github.enterprise.com",
		},
		{
			name:     "https URL with trailing slash",
			input:    "https://github.enterprise.com/",
			expected: "github.enterprise.com",
		},
		{
			name:     "uppercase URL",
			input:    "HTTPS://GitHub.Enterprise.Com",
			expected: "github.enterprise.com",
		},
		{
			name:     "URL with whitespace",
			input:    "  https://github.enterprise.com  ",
			expected: "github.enterprise.com",
		},
		{
			name:     "hostname with port",
			input:    "https://github.enterprise.com:8443",
			expected: "github.enterprise.com:8443",
		},
		{
			name:     "hostname only with port",
			input:    "github.enterprise.com:8443",
			expected: "github.enterprise.com:8443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeEnterpriseURL(tt.input)
			if result != tt.expected {
				t.Errorf("normalizeEnterpriseURL(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestNormalizeEnterpriseURL_Matching(t *testing.T) {
	// Test that webhook config URL and GitHub header match after normalization
	tests := []struct {
		name          string
		webhookConfig string // URL set in webhook configuration
		githubHeader  string // X-GitHub-Enterprise-Host header value
		shouldMatch   bool
	}{
		{
			name:          "full URL matches hostname",
			webhookConfig: "https://github.enterprise.com",
			githubHeader:  "github.enterprise.com",
			shouldMatch:   true,
		},
		{
			name:          "both full URLs",
			webhookConfig: "https://github.enterprise.com",
			githubHeader:  "https://github.enterprise.com",
			shouldMatch:   true,
		},
		{
			name:          "both hostnames",
			webhookConfig: "github.enterprise.com",
			githubHeader:  "github.enterprise.com",
			shouldMatch:   true,
		},
		{
			name:          "case insensitive",
			webhookConfig: "https://GitHub.Enterprise.Com",
			githubHeader:  "github.enterprise.com",
			shouldMatch:   true,
		},
		{
			name:          "different hosts should not match",
			webhookConfig: "https://github.enterprise1.com",
			githubHeader:  "github.enterprise2.com",
			shouldMatch:   false,
		},
		{
			name:          "github.com (empty) should not match enterprise",
			webhookConfig: "",
			githubHeader:  "github.enterprise.com",
			shouldMatch:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			normalizedConfig := normalizeEnterpriseURL(tt.webhookConfig)
			normalizedHeader := normalizeEnterpriseURL(tt.githubHeader)
			matched := normalizedConfig == normalizedHeader
			if matched != tt.shouldMatch {
				t.Errorf("normalizeEnterpriseURL(%q) = %q, normalizeEnterpriseURL(%q) = %q, matched = %v, want %v",
					tt.webhookConfig, normalizedConfig, tt.githubHeader, normalizedHeader, matched, tt.shouldMatch)
			}
		})
	}
}

func TestWebhookRevisionInvalidatesDelivery(t *testing.T) {
	ctx := sandboxTestRequest(t)
	repo := NewKubernetesWebhookRepository(fake.NewSimpleClientset(), "default")
	w := entities.NewWebhook("hook", "test", "alice", entities.WebhookTypeCustom)
	w.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("t", "test")})
	g, _ := auth.IssueWebhook[auth.WebhookCreate](ctx, w.ID(), w)
	if repo.Create(ctx, w) == nil || repo.Create(g.Bind(ctx), w) != nil {
		t.Fatal("create authorization")
	}
	delivery := ports.BindWebhookDispatch(ctx, w, "custom", "custom:1", []byte("body"))
	if _, won, err := repo.ClaimDelivery(delivery, w.ID(), "custom:1"); err != nil || !won {
		t.Fatal("claim")
	}
	changed := ports.BindWebhookDispatch(ctx, w, "custom", "custom:1", []byte("different"))
	if _, _, err := repo.ClaimDelivery(changed, w.ID(), "custom:1"); err == nil {
		t.Fatal("changed body")
	}
	stale, err := repo.Get(ctx, w.ID())
	if err != nil {
		t.Fatal(err)
	}
	update, _ := auth.IssueWebhook[auth.WebhookUpdate](ctx, w.ID(), w)
	w.SetName("changed")
	if err := repo.Update(update.Bind(ctx), w); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(update.Bind(ctx), stale); err == nil {
		t.Fatal("lost update")
	}
	if err := repo.CompleteDelivery(delivery, w.ID(), entities.NewWebhookDeliveryRecord("custom:1", entities.DeliveryStatusProcessed)); err == nil {
		t.Fatal("obsolete completion")
	}
	if _, _, err := repo.ClaimDelivery(ports.BindWebhookDispatch(ctx, w, "custom", "custom:1", []byte("body")), w.ID(), "custom:1"); err == nil {
		t.Fatal("obsolete replay")
	}
}
