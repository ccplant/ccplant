package resource_transfer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
)

type ownershipWebhookRepo struct {
	portrepos.WebhookRepository
	mu sync.Mutex
	w  *entities.Webhook
}

type ownershipSessionProfileRepo struct {
	profile *entities.SessionProfile
	created *entities.SessionProfile
}

func (r *ownershipSessionProfileRepo) Create(context.Context, *entities.SessionProfile, auth.ProfileCreateGrant) error {
	return errors.New("profile copies must use Copy")
}

func (r *ownershipSessionProfileRepo) Copy(_ context.Context, _, profile *entities.SessionProfile, _ auth.ProfileCopyGrant) error {
	r.created = profile
	return nil
}

func (r *ownershipSessionProfileRepo) Get(context.Context, string) (*entities.SessionProfile, error) {
	return r.profile, nil
}

func (r *ownershipSessionProfileRepo) List(context.Context, portrepos.SessionProfileFilter) ([]*entities.SessionProfile, error) {
	return []*entities.SessionProfile{r.profile}, nil
}

func (r *ownershipSessionProfileRepo) Update(_ context.Context, profile *entities.SessionProfile, _ auth.ProfileWriteGrant) error {
	r.profile = profile
	return nil
}

func (r *ownershipSessionProfileRepo) Delete(context.Context, string, auth.ProfileDeleteGrant) error {
	return nil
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
	result, err := uc.Transfer(profileTransferContext(t, member("alice", "org/team")), Request{ResourceType: ResourceWebhook, ResourceID: "w", TargetScope: entities.ScopeTeam, TargetUserID: "alice", TargetTeamID: "org/team", DryRun: true, Actor: member("alice", "org/team")})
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
			_, err := uc.Transfer(profileTransferContext(t, member("alice", team)), Request{ResourceType: ResourceWebhook, ResourceID: "w", TargetScope: entities.ScopeTeam, TargetUserID: "alice", TargetTeamID: team, Actor: member("alice", team)})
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

func TestPersonalSessionProfileCopyToTeamPreservesSourceAndDetachesTargetSecretReferences(t *testing.T) {
	newRepo := func() *ownershipSessionProfileRepo {
		profile := entities.NewSessionProfile("profile", "profile", "alice")
		cfg := entities.NewSessionProfileConfig()
		cfg.SetSecretIDs([]string{"personal-secret"})
		cfg.SetEnvironment(map[string]string{"PRESERVED": "value"})
		cfg.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", APIKey: "write-only-key"})
		profile.SetConfig(cfg)
		return &ownershipSessionProfileRepo{profile: profile}
	}

	t.Run("commit", func(t *testing.T) {
		repo := newRepo()
		result, err := New(WithSessionProfileRepository(repo)).Transfer(profileTransferContext(t, member("alice", "org/team")), Request{
			ResourceType: ResourceSessionProfile, ResourceID: "profile", TargetScope: entities.ScopeTeam,
			TargetUserID: "alice", TargetTeamID: "org/team", Actor: member("alice", "org/team"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) != 1 {
			t.Fatalf("warnings = %#v, want secret reference removal warning", result.Warnings)
		}
		if result.Status != "copied" || result.TargetResourceID == "" || result.TargetResourceID == repo.profile.ID() {
			t.Fatalf("copy result = %+v", result)
		}
		if repo.profile.Scope() != entities.ScopeUser || repo.profile.TeamID() != "" {
			t.Fatalf("source ownership = (%s,%s), want (user,empty)", repo.profile.Scope(), repo.profile.TeamID())
		}
		sourceConfig := repo.profile.Config()
		if got := sourceConfig.SecretIDs(); len(got) != 1 || got[0] != "personal-secret" {
			t.Fatalf("source SecretIDs = %#v, want preserved", got)
		}
		if repo.created == nil || repo.created.Scope() != entities.ScopeTeam || repo.created.TeamID() != "org/team" {
			t.Fatalf("copied profile = %+v, want team-owned copy", repo.created)
		}
		cfg := repo.created.Config()
		if got := cfg.SecretIDs(); len(got) != 0 {
			t.Fatalf("SecretIDs = %#v, want detached", got)
		}
		if got := cfg.Environment()["PRESERVED"]; got != "value" {
			t.Fatalf("environment = %q, want preserved", got)
		}
		if connection := cfg.CodexConnection(); connection == nil || connection.APIKey != "write-only-key" {
			t.Fatal("copied profile did not preserve write-only connection secret")
		}
	})

	t.Run("dry run", func(t *testing.T) {
		repo := newRepo()
		result, err := New(WithSessionProfileRepository(repo)).Transfer(profileTransferContext(t, member("alice", "org/team")), Request{
			ResourceType: ResourceSessionProfile, ResourceID: "profile", TargetScope: entities.ScopeTeam,
			TargetUserID: "alice", TargetTeamID: "org/team", DryRun: true, Actor: member("alice", "org/team"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) != 1 {
			t.Fatalf("warnings = %#v, want secret reference removal warning", result.Warnings)
		}
		if repo.profile.Scope() != entities.ScopeUser {
			t.Fatalf("dry-run scope = %s, want user", repo.profile.Scope())
		}
		cfg := repo.profile.Config()
		if got := cfg.SecretIDs(); len(got) != 1 || got[0] != "personal-secret" {
			t.Fatalf("dry-run SecretIDs = %#v, want unchanged", got)
		}
	})
}

func member(id string, teams ...string) *entities.User {
	u := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	u.SetResolvedTeamIDs(teams)
	return u
}

type profileTransferAuthService struct {
	services.AuthService
	user *entities.User
}

func (s profileTransferAuthService) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	return s.user, nil
}

func profileTransferContext(t *testing.T, user *entities.User) context.Context {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/resources/transfer", nil)
	req.Header.Set("X-API-Key", "test")
	c := echo.New().NewContext(req, httptest.NewRecorder())
	handler := auth.AuthMiddleware(config.StaticProvider{Config: &config.Config{}}, profileTransferAuthService{user: user})
	if err := handler(func(echo.Context) error { return nil })(c); err != nil {
		t.Fatal(err)
	}
	return c.Request().Context()
}
