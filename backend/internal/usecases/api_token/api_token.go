// Package api_token contains the use cases that implement the multi API token
// CRUD endpoints (list, create, get, delete). Authorization is enforced inside
// each use case so the HTTP controller stays thin.
package api_token

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// maxIDRetries is the number of times Create retries with a freshly generated
// token ID when the repository reports a collision. With 128 bits of entropy
// this should never happen in practice, but the loop keeps creation
// collision-safe.
const maxIDRetries = 5

// AuthService provides the auth-side operations the use cases need: loading a
// newly created token so it authenticates immediately, and revoking a deleted
// token's secret from the in-memory auth map.
type AuthService interface {
	LoadAPIToken(ctx context.Context, token *entities.APIToken) error
	RevokeAPIToken(secret string)
}

// ErrUnknownAPITokenRole indicates that an issuance role is not defined.
var ErrUnknownAPITokenRole = errors.New("unknown API token role")

// ErrAPITokenRoleMustBeUsedAlone rejects extra grants on a restricted role.
var ErrAPITokenRoleMustBeUsedAlone = errors.New("session-task-runner must be used alone")

// --- Create ---

// CreateAPITokenInput is the request to create a new token.
type CreateAPITokenInput struct {
	// Name is the human-readable token name (optional but recommended).
	Name string
	// Scope is "user" or "team".
	Scope string
	// TeamID is required when Scope == "team".
	TeamID string
	// Permissions is the requested permission set; each must be granted by
	// the caller (no broader than caller).
	Permissions []entities.Permission
	// Roles are expanded before delegation is checked.
	Roles []string
	// ExpiresAt is the optional expiration time.
	ExpiresAt *time.Time
}

// CreateAPITokenOutput is the result of a successful creation. It includes the
// plaintext secret, which is returned exactly once to the caller.
type CreateAPITokenOutput struct {
	Token *entities.APIToken
}

// CreateAPITokenUseCase creates new named API tokens.
type CreateAPITokenUseCase struct {
	repo        repositories.APITokenRepository
	authService AuthService
}

// NewCreateAPITokenUseCase constructs a CreateAPITokenUseCase.
func NewCreateAPITokenUseCase(repo repositories.APITokenRepository, authService AuthService) *CreateAPITokenUseCase {
	return &CreateAPITokenUseCase{repo: repo, authService: authService}
}

// Execute creates the token.
func (uc *CreateAPITokenUseCase) Execute(ctx context.Context, in *CreateAPITokenInput) (*CreateAPITokenOutput, error) {
	if in == nil {
		return nil, auth.ErrAPITokenDenied
	}
	g, owner, err := collection(ctx, entities.PermissionAPITokenIssue, in.Scope, in.TeamID)
	if err != nil {
		return nil, err
	}
	if slices.Contains(in.Roles, entities.APITokenRoleSessionTaskRunner) && (len(in.Roles) != 1 || len(in.Permissions) != 0) {
		return nil, ErrAPITokenRoleMustBeUsedAlone
	}
	permissions := in.Permissions
	if len(in.Roles) > 0 {
		permissions = slices.Clone(permissions)
		for _, role := range in.Roles {
			grants := entities.APITokenRolePermissions(role)
			if len(grants) == 0 {
				return nil, ErrUnknownAPITokenRole
			}
			for _, permission := range grants {
				if !slices.Contains(permissions, permission) {
					permissions = append(permissions, permission)
				}
			}
		}
	}
	if len(permissions) == 0 {
		return nil, errors.New("permissions cannot be empty")
	}
	actor, _ := auth.AuthenticatedPrincipalFromContext(ctx)
	createdBy := entities.UserID(actor.StorageIdentity().ActorID)
	scope, userID := entities.APITokenScopeUser, owner
	if in.TeamID != "" {
		scope, userID = entities.APITokenScopeTeam, auth.ServiceAccountTokenUserID(in.TeamID)
	}
	// Generate ID + secret with collision-safe retry.
	var token *entities.APIToken
	for attempt := 0; attempt < maxIDRetries; attempt++ {
		id, err := apitoken.GenerateTokenID()
		if err != nil {
			return nil, fmt.Errorf("failed to generate token id: %w", err)
		}
		secret, err := apitoken.GenerateSecret()
		if err != nil {
			return nil, fmt.Errorf("failed to generate token secret: %w", err)
		}
		token = entities.NewAPIToken(
			id, secret, apitoken.DisplayPrefix(secret), in.Name,
			scope, userID, in.TeamID,
			permissions, in.ExpiresAt, createdBy,
		)
		if err := CreateGranted(ctx, uc.repo, g, entities.PermissionAPITokenIssue, token); err != nil {
			if errors.Is(err, entities.ErrAPITokenAlreadyExists) {
				token = nil
				continue // extremely unlikely; retry with a new ID
			}
			return nil, fmt.Errorf("failed to persist api token: %w", err)
		}
		break
	}
	if token == nil {
		return nil, errors.New("failed to generate a unique token id after retries")
	}

	// Load into auth service for immediate authentication.
	if uc.authService != nil {
		if err := uc.authService.LoadAPIToken(ctx, token); err != nil {
			// Best-effort: the token is persisted; it will be loaded on the
			// next bootstrap. Log via the returned error.
			return &CreateAPITokenOutput{Token: token}, fmt.Errorf("token persisted but failed to load into auth service: %w", err)
		}
	}

	return &CreateAPITokenOutput{Token: token}, nil
}

// authorizeCreate enforces scope-based creation authorization.
// CreateGranted is the shared issuance boundary for self-service and admin requests.
func CreateGranted(ctx context.Context, repo repositories.APITokenRepository, g auth.APITokenGrant, op entities.Permission, t *entities.APIToken) error {
	if (op != entities.PermissionAPITokenIssue && op != entities.PermissionLocalUserTokenCreate) || !g.Allows(ctx, op, t) {
		return auth.ErrAPITokenDenied
	}
	return repo.Create(ctx, t)
}

func collection(ctx context.Context, op entities.Permission, scope, team string) (auth.APITokenGrant, entities.UserID, error) {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return auth.APITokenGrant{}, "", auth.ErrAPITokenDenied
	}
	var owner entities.UserID
	switch entities.APITokenScope(scope) {
	case "", entities.APITokenScopeUser:
		if team != "" {
			return auth.APITokenGrant{}, "", errors.New("invalid scope for team_id")
		}
		owner = entities.UserID(actor.StorageIdentity().ActorID)
	case entities.APITokenScopeTeam:
		if team == "" {
			return auth.APITokenGrant{}, "", errors.New("team_id is required for team-scoped tokens")
		}
	default:
		return auth.APITokenGrant{}, "", errors.New("invalid scope")
	}
	g, err := auth.GrantAPIToken(ctx, op, owner, team, "")
	return g, owner, err
}

// --- List ---

// ListAPITokenInput is the request to list tokens.
type ListAPITokenInput struct {
	Scope  string // "" | "user" | "team"
	TeamID string
}

// ListAPITokenOutput is the list result (tokens without secrets are produced
// by the controller; the entities here still carry secrets and must not be
// serialized directly).
type ListAPITokenOutput struct {
	Tokens []*entities.APIToken
}

// ListAPITokenUseCase lists API tokens the caller is allowed to see.
type ListAPITokenUseCase struct {
	repo repositories.APITokenRepository
}

// NewListAPITokenUseCase constructs a ListAPITokenUseCase.
func NewListAPITokenUseCase(repo repositories.APITokenRepository) *ListAPITokenUseCase {
	return &ListAPITokenUseCase{repo: repo}
}

// Execute lists the tokens.
func (uc *ListAPITokenUseCase) Execute(ctx context.Context, in *ListAPITokenInput) (*ListAPITokenOutput, error) {
	if in == nil {
		return nil, auth.ErrAPITokenDenied
	}
	g, owner, err := collection(ctx, entities.PermissionAPITokenList, in.Scope, in.TeamID)
	if err != nil {
		return nil, err
	}
	var tokens []*entities.APIToken
	if owner != "" {
		tokens, err = uc.repo.ListByOwner(ctx, owner)
	} else {
		tokens, err = uc.repo.ListByTeam(ctx, in.TeamID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to list api tokens: %w", err)
	}
	tokens, err = g.Filter(ctx, entities.PermissionAPITokenList, tokens)
	if err != nil {
		return nil, err
	}
	return &ListAPITokenOutput{Tokens: tokens}, nil
}

// --- Get ---

// GetAPITokenInput is the request to get a single token's metadata.
type GetAPITokenInput struct {
	TokenID string
}

// GetAPITokenOutput is the get result.
type GetAPITokenOutput struct {
	Token *entities.APIToken
}

// GetAPITokenUseCase fetches a single token's metadata.
type GetAPITokenUseCase struct {
	repo repositories.APITokenRepository
}

// NewGetAPITokenUseCase constructs a GetAPITokenUseCase.
func NewGetAPITokenUseCase(repo repositories.APITokenRepository) *GetAPITokenUseCase {
	return &GetAPITokenUseCase{repo: repo}
}

// Execute fetches the token. It returns entities.ErrAPITokenNotFound both when
// the token does not exist and when the caller is not authorized to see it, so
// the HTTP layer can return a uniform 404 without leaking cross-scope
// existence.
func (uc *GetAPITokenUseCase) Execute(ctx context.Context, in *GetAPITokenInput) (*GetAPITokenOutput, error) {
	if in == nil {
		return nil, auth.ErrAPITokenDenied
	}
	grant, err := auth.GrantAPIToken(ctx, entities.PermissionAPITokenRead, "", "", in.TokenID)
	if err != nil {
		return nil, err
	}
	token, err := uc.repo.GetByID(ctx, in.TokenID)
	if err != nil {
		if errors.Is(err, entities.ErrAPITokenNotFound) {
			return nil, entities.ErrAPITokenNotFound
		}
		return nil, fmt.Errorf("failed to get api token: %w", err)
	}
	if !grant.Allows(ctx, entities.PermissionAPITokenRead, token) {
		// Do not leak existence across scopes.
		return nil, entities.ErrAPITokenNotFound
	}
	return &GetAPITokenOutput{Token: token}, nil
}

// --- Delete ---

// DeleteAPITokenInput is the request to delete a token.
type DeleteAPITokenInput struct {
	TokenID string
}

// DeleteAPITokenUseCase deletes tokens with creator-or-admin authorization for
// team tokens and owner-only authorization for personal tokens. It is
// idempotent: deleting a non-existent or not-authorized token returns nil so
// the HTTP layer can answer 204 without leaking cross-scope existence.
type DeleteAPITokenUseCase struct {
	repo        repositories.APITokenRepository
	authService AuthService
}

// NewDeleteAPITokenUseCase constructs a DeleteAPITokenUseCase.
func NewDeleteAPITokenUseCase(repo repositories.APITokenRepository, authService AuthService) *DeleteAPITokenUseCase {
	return &DeleteAPITokenUseCase{repo: repo, authService: authService}
}

// Execute deletes the token.
func (uc *DeleteAPITokenUseCase) Execute(ctx context.Context, in *DeleteAPITokenInput) error {
	if in == nil {
		return auth.ErrAPITokenDenied
	}
	grant, err := auth.GrantAPIToken(ctx, entities.PermissionAPITokenRevoke, "", "", in.TokenID)
	if err != nil {
		return err
	}
	token, err := uc.repo.GetByID(ctx, in.TokenID)
	if err != nil {
		if errors.Is(err, entities.ErrAPITokenNotFound) {
			// Idempotent: a nonexistent token is "deleted" from the caller's
			// perspective. We do not leak whether it existed in another scope.
			return nil
		}
		return fmt.Errorf("failed to get api token: %w", err)
	}

	revocation, ok := grant.Revoke(ctx, token)
	if !ok {
		// Not authorized to delete. Return nil (idempotent, no leak) without
		// actually deleting or revoking.
		return nil
	}

	if err := DeleteGranted(ctx, uc.repo, revocation, token); err != nil {
		return fmt.Errorf("failed to delete api token: %w", err)
	}
	// Immediate revocation: remove the secret from the in-memory auth map so
	// the token stops authenticating right away, before any cache TTL.
	if uc.authService != nil {
		uc.authService.RevokeAPIToken(token.Secret())
	}
	return nil
}

// DeleteGranted refuses adapters without conditional deletion.
func DeleteGranted(ctx context.Context, repo repositories.APITokenRepository, r auth.APITokenRevocation, t *entities.APIToken) error {
	adapter, ok := repo.(interface {
		DeleteGranted(context.Context, auth.APITokenRevocation, *entities.APIToken) error
	})
	if !ok || !r.Matches(ctx, t) {
		return auth.ErrAPITokenDenied
	}
	return adapter.DeleteGranted(ctx, r, t)
}
