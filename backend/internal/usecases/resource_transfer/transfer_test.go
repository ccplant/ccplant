package resource_transfer

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type ownershipWebhookRepo struct {
	portrepos.WebhookRepository
	mu sync.Mutex
	w  *entities.Webhook
}

func (r *ownershipWebhookRepo) Get(context.Context, string) (*entities.Webhook, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copy := entities.NewWebhook(r.w.ID(), r.w.Name(), r.w.UserID(), r.w.WebhookType())
	copy.SetOwnership(r.w.Scope(), r.w.UserID(), r.w.TeamID())
	return copy, nil
}

func (r *ownershipWebhookRepo) TransferOwnership(_ context.Context, _ string, expected, target portrepos.ResourceOwnership) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w.Scope() != expected.Scope || r.w.UserID() != expected.OwnerID || r.w.TeamID() != expected.TeamID {
		return portrepos.ErrResourceOwnershipConflict
	}
	r.w.SetOwnership(target.Scope, target.OwnerID, target.TeamID)
	return nil
}

func TestTransferDryRunHasNoSideEffect(t *testing.T) {
	repo := &ownershipWebhookRepo{w: entities.NewWebhook("w", "webhook", "alice", entities.WebhookTypeCustom)}
	uc := New(WithWebhookRepository(repo))
	result, err := uc.Transfer(context.Background(), Request{ResourceType: ResourceWebhook, ResourceID: "w", TargetScope: entities.ScopeTeam, TargetUserID: "alice", TargetTeamID: "org/team", DryRun: true, Actor: member("alice", "org/team")})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "dry_run" || repo.w.Scope() != entities.ScopeUser {
		t.Fatalf("dry-run changed ownership: result=%+v scope=%s", result, repo.w.Scope())
	}
}

func TestConcurrentTransfersHaveSingleWinner(t *testing.T) {
	repo := &ownershipWebhookRepo{w: entities.NewWebhook("w", "webhook", "alice", entities.WebhookTypeCustom)}
	uc := New(WithWebhookRepository(repo))
	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, team := range []string{"org/a", "org/b"} {
		go func(team string) {
			<-start
			_, err := uc.Transfer(context.Background(), Request{ResourceType: ResourceWebhook, ResourceID: "w", TargetScope: entities.ScopeTeam, TargetUserID: "alice", TargetTeamID: team, Actor: member("alice", team)})
			errs <- err
		}(team)
	}
	close(start)
	var success, conflict int
	for range 2 {
		if err := <-errs; err == nil {
			success++
		} else if errors.Is(err, portrepos.ErrResourceOwnershipConflict) || err.Error() == "access denied" {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
}

func TestTransferAuthorizationPrecedesPersistence(t *testing.T) {
	repo := &ownershipWebhookRepo{w: entities.NewWebhook("w", "webhook", "alice", entities.WebhookTypeCustom)}
	uc := New(WithWebhookRepository(repo))
	_, err := uc.Transfer(context.Background(), Request{ResourceType: ResourceWebhook, ResourceID: "w", TargetScope: entities.ScopeUser, TargetUserID: "mallory", Actor: member("alice")})
	if err == nil || err.Error() != "cannot transfer to another user" {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.w.UserID() != "alice" {
		t.Fatal("unauthorized transfer changed owner")
	}
}

func member(id string, teams ...string) *entities.User {
	u := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	u.SetResolvedTeamIDs(teams)
	return u
}
