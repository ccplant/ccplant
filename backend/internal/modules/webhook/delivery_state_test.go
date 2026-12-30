package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	infrrepos "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestGitHubDeliveryRetryCreatesExactlyOneSession(t *testing.T) {
	const secret = "delivery-state-secret"
	ec := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
	ec.Request().Header.Set("X-API-Key", "test")
	if err := auth.AuthMiddleware(&config.Config{}, webhookAuthFixture{})(func(echo.Context) error { return nil })(ec); err != nil {
		t.Fatal(err)
	}
	ctx := ec.Request().Context()
	repo := infrrepos.NewKubernetesWebhookRepository(fake.NewSimpleClientset(), "default")
	webhook := entities.NewWebhook("webhook-1", "delivery", "alice", entities.WebhookTypeGitHub)
	webhook.SetSecret(secret)
	github := entities.NewWebhookGitHubConfig()
	github.SetAllowedRepositories([]string{"owner/repo"})
	webhook.SetGitHub(github)
	trigger := entities.NewWebhookTrigger("trigger-1", "push")
	githubConditions := entities.NewWebhookGitHubConditions()
	githubConditions.SetEvents([]string{"push"})
	conditions := entities.WebhookTriggerConditions{}
	conditions.SetGitHub(githubConditions)
	trigger.SetConditions(conditions)
	webhook.SetTriggers([]entities.WebhookTrigger{trigger})
	g, _ := auth.IssueWebhook[auth.WebhookCreate](ctx, webhook.ID(), webhook)
	if err := repo.Create(g.Bind(ctx), webhook); err != nil {
		t.Fatal(err)
	}
	manager := &webhookLaunchSessionManager{}
	controller := NewWebhookGitHubController(repo, manager, nil)
	body := []byte(`{"ref":"refs/heads/main","repository":{"full_name":"owner/repo","default_branch":"main"},"sender":{"login":"sender","id":1}}`)

	first := invokeGitHubDelivery(t, controller, secret, "delivery-1", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := invokeGitHubDelivery(t, controller, secret, "delivery-1", body)
	if second.Code != http.StatusOK {
		t.Fatalf("retry status = %d body=%s", second.Code, second.Body.String())
	}
	if manager.createCalls != 1 {
		t.Fatalf("CreateSession calls = %d, want 1", manager.createCalls)
	}
	restored, err := repo.Get(ctx, webhook.ID())
	if err != nil {
		t.Fatal(err)
	}
	if restored.DeliveryCount() != 1 || restored.LastDelivery().Status() != entities.DeliveryStatusProcessed {
		t.Fatalf("delivery count/status = %d/%v", restored.DeliveryCount(), restored.LastDelivery())
	}

	outside := bytes.Replace(body, []byte("owner/repo"), []byte("owner/other"), 1)
	skipped := invokeGitHubDelivery(t, controller, secret, "delivery-2", outside)
	if skipped.Code != http.StatusOK || manager.createCalls != 1 {
		t.Fatalf("out-of-scope delivery: status=%d createCalls=%d", skipped.Code, manager.createCalls)
	}
	restored, err = repo.Get(ctx, webhook.ID())
	if err != nil {
		t.Fatal(err)
	}
	if restored.DeliveryCount() != 2 || restored.LastDelivery().Status() != entities.DeliveryStatusSkipped {
		t.Fatalf("delivery count/status = %d/%v", restored.DeliveryCount(), restored.LastDelivery())
	}
}

func invokeGitHubDelivery(t *testing.T, controller *WebhookGitHubController, secret, deliveryID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	h := hmac.New(sha256.New, []byte(secret))
	_, _ = h.Write(body)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/hooks/github/webhook-1", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", deliveryID)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(h.Sum(nil)))
	rec := httptest.NewRecorder()
	ec := e.NewContext(req, rec)
	ec.SetPath("/hooks/github/:id")
	ec.SetParamNames("id")
	ec.SetParamValues("webhook-1")
	if err := controller.HandleGitHubWebhook(ec); err != nil {
		t.Fatal(err)
	}
	return rec
}
