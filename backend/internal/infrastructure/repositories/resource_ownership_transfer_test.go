package repositories

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSessionProfileUpdateTransfersToAuthorizedTeamThroughEncryptedKV(t *testing.T) {
	ctx := context.Background()
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "profiles.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	keyring, err := kvstore.NewLocalKeyring("current", map[string]string{
		"current": base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := kvstore.NewEncryptedStore(backend, keyring)
	if err != nil {
		t.Fatal(err)
	}
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := NewKubernetesSessionProfileRepository(client, "ns")
	alice := authzscope.WithPrincipal(ctx, authzscope.Principal{
		ActorID: "alice", UserID: "alice", TeamIDs: []string{"org/team"},
	})
	profile := entities.NewSessionProfile("profile", "Profile", "alice")
	if err := repo.create(alice, profile, nil); err != nil {
		t.Fatal(err)
	}

	profile.SetOwnership(entities.ScopeTeam, "alice", "org/team")
	if err := repo.updateProfile(alice, profile, nil); err != nil {
		t.Fatalf("transfer profile to authorized team: %v", err)
	}
	got, err := repo.Get(alice, profile.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope() != entities.ScopeTeam || got.TeamID() != "org/team" {
		t.Fatalf("ownership=(%q,%q), want=(team,org/team)", got.Scope(), got.TeamID())
	}
}

func TestSessionProfileUpdateRejectsTransferToUnauthorizedTeamThroughEncryptedKV(t *testing.T) {
	ctx := context.Background()
	backend, err := kvstore.NewLibSQLStore(ctx, "file://"+filepath.Join(t.TempDir(), "profiles.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	keyring, err := kvstore.NewLocalKeyring("current", map[string]string{
		"current": base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := kvstore.NewEncryptedStore(backend, keyring)
	if err != nil {
		t.Fatal(err)
	}
	client := kvstore.NewKubernetesAdapter(fake.NewSimpleClientset(), store)
	repo := NewKubernetesSessionProfileRepository(client, "ns")
	alice := authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: "alice", UserID: "alice"})
	profile := entities.NewSessionProfile("profile", "Profile", "alice")
	if err := repo.create(alice, profile, nil); err != nil {
		t.Fatal(err)
	}

	profile.SetOwnership(entities.ScopeTeam, "alice", "org/other")
	if err := repo.updateProfile(alice, profile, nil); !errors.Is(err, kvstore.ErrAccessDenied) {
		t.Fatalf("unauthorized transfer error=%v, want access denied", err)
	}
}

func TestSessionProfileTransferOwnershipToTeamDetachesSecretReferencesAtomically(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSessionProfileRepository(client, "ns")
	profile := entities.NewSessionProfile("profile", "Profile", "alice")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"personal-secret"})
	cfg.SetEnvironment(map[string]string{"PRESERVED": "value"})
	profile.SetConfig(cfg)
	if err := repo.create(ctx, profile, nil); err != nil {
		t.Fatal(err)
	}

	from := portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}
	to := portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"}
	if err := repo.transferOwnership(ctx, profile.ID(), from, to, nil); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, profile.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope() != entities.ScopeTeam || got.TeamID() != "org/team" {
		t.Fatalf("ownership=(%q,%q), want=(team,org/team)", got.Scope(), got.TeamID())
	}
	gotConfig := got.Config()
	if ids := gotConfig.SecretIDs(); len(ids) != 0 {
		t.Fatalf("SecretIDs = %#v, want detached", ids)
	}
	if value := gotConfig.Environment()["PRESERVED"]; value != "value" {
		t.Fatalf("environment = %q, want preserved", value)
	}
}

func TestSlackBotTransferPreservesWriteOnlyTokensAndRejectsStaleOwner(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	repo := NewKubernetesSlackBotRepository(client, "ns")
	bot := entities.NewSlackBot("bot", "bot", "alice")
	bot.SetTeams([]string{"org/previous-team"})
	bot.SetBotToken("write-only-bot-token")
	bot.SetAppToken("write-only-app-token")
	if err := repo.Create(slackCreateContext(t, bot), bot); err != nil {
		t.Fatal(err)
	}
	from := portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}
	to := portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"}
	ctx = slackActorContext(t, "alice", "org/team")
	grant, ok := auth.IssueSlackBot[auth.SlackBotTransfer](ctx, bot.ID(), bot)
	if !ok {
		t.Fatal("grant")
	}
	ctx, ok = auth.BindSlackBotTransfer(ctx, grant, bot, to.Scope, to.OwnerID, to.TeamID)
	if !ok {
		t.Fatal("destination")
	}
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
	transferred, err := repo.Get(ctx, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if len(transferred.Teams()) != 0 {
		t.Fatalf("transferred bot retained previous team settings: %v", transferred.Teams())
	}
	if err := repo.Update(ctx, bot); !errors.Is(err, portrepos.ErrResourceOwnershipConflict) {
		t.Fatalf("stale SlackBot update error=%v", err)
	}
	if err := repo.TransferOwnership(ctx, "bot", from, portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}); !errors.Is(err, portrepos.ErrResourceOwnershipConflict) {
		t.Fatalf("stale transfer error=%v", err)
	}
}

func TestWebhookDeleteCreateRaceCannotOverwriteReplacement(t *testing.T) {
	ctx := sandboxTestRequest(t, "org/team")
	client := fake.NewSimpleClientset()
	repo := NewKubernetesWebhookRepository(client, "ns")
	original := entities.NewWebhook("hook", "original", "alice", entities.WebhookTypeCustom)
	original.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "trigger")})
	original.SetSecret("original-secret")
	create, _ := auth.IssueWebhook[auth.WebhookCreate](ctx, "hook", original)
	if err := repo.Create(create.Bind(ctx), original); err != nil {
		t.Fatal(err)
	}
	transfer, _ := auth.IssueWebhook[auth.WebhookTransfer](ctx, "hook", original)
	stale, ok := auth.BindWebhookTransfer(ctx, transfer, original, entities.ScopeTeam, "alice", "org/team")
	if !ok {
		t.Fatal("transfer")
	}
	g, ok := auth.IssueWebhook[auth.WebhookDelete](ctx, "hook", original)
	if !ok {
		t.Fatal("delete grant")
	}
	ctx = g.Bind(ctx)
	if err := repo.Delete(ctx, "hook"); err != nil {
		t.Fatal(err)
	}
	replacement := entities.NewWebhook("hook", "replacement", "alice", entities.WebhookTypeCustom)
	replacement.SetTriggers([]entities.WebhookTrigger{entities.NewWebhookTrigger("trigger", "trigger")})
	replacement.SetSecret("replacement-secret")
	newGrant, _ := auth.IssueWebhook[auth.WebhookCreate](ctx, "hook", replacement)
	if err := repo.Create(newGrant.Bind(ctx), replacement); err != nil {
		t.Fatal(err)
	}
	err := repo.TransferOwnership(stale, "hook", portrepos.ResourceOwnership{Scope: entities.ScopeUser, OwnerID: "alice"}, portrepos.ResourceOwnership{Scope: entities.ScopeTeam, OwnerID: "alice", TeamID: "org/team"})
	if !errors.Is(err, portrepos.ErrResourceOwnershipConflict) {
		t.Fatalf("replacement overwrite error=%v", err)
	}
	got, err := repo.Get(ctx, "hook")
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID() != "alice" || got.Name() != "replacement" || got.Secret() != "replacement-secret" {
		t.Fatalf("replacement changed: owner=%s name=%s", got.UserID(), got.Name())
	}
}
