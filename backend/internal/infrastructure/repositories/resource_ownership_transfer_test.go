package repositories

import (
	"context"
	"errors"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSlackBotTransferPreservesWriteOnlyTokensAndRejectsStaleOwner(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSlackBotRepository(client, "ns")
	bot := entities.NewSlackBot("bot", "bot", "alice")
	bot.SetBotToken("write-only-bot-token")
	bot.SetAppToken("write-only-app-token")
	if err := repo.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	from := portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}
	to := portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"}
	if err := repo.TransferOwnership(ctx, "bot", from, to); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets("ns").Get(ctx, slackBotSecretName("bot"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["bot-token"]) != "write-only-bot-token" || string(secret.Data["app-token"]) != "write-only-app-token" {
		t.Fatal("transfer changed write-only token data")
	}
	if err := repo.TransferOwnership(ctx, "bot", from, portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}); !errors.Is(err, portrepos.ErrResourceOwnershipConflict) {
		t.Fatalf("stale transfer error=%v", err)
	}
}

func TestWebhookDeleteCreateRaceCannotOverwriteReplacement(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	repo := NewKubernetesWebhookRepository(client, "ns")
	original := entities.NewWebhook("hook", "original", "alice", entities.WebhookTypeCustom)
	original.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "trigger")})
	original.SetSecret("original-secret")
	if err := repo.Create(ctx, original); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, "hook"); err != nil {
		t.Fatal(err)
	}
	replacement := entities.NewWebhook("hook", "replacement", "bob", entities.WebhookTypeCustom)
	replacement.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "trigger")})
	replacement.SetSecret("replacement-secret")
	if err := repo.Create(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	err := repo.TransferOwnership(ctx, "hook", portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}, portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"})
	if !errors.Is(err, portrepos.ErrResourceOwnershipConflict) {
		t.Fatalf("replacement overwrite error=%v", err)
	}
	got, err := repo.Get(ctx, "hook")
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID() != "bob" || got.Name() != "replacement" || got.Secret() != "replacement-secret" {
		t.Fatalf("replacement changed: owner=%s name=%s", got.UserID(), got.Name())
	}
}
