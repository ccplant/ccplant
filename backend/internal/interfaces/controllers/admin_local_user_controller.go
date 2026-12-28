package controllers

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	apitokenuc "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type LocalUserTokenAuth interface {
	LoadAPIToken(ctx context.Context, token *entities.APIToken) error
}

type AdminLocalUserController struct {
	users  portrepos.LocalUserRepository
	tokens portrepos.APITokenRepository
	auth   LocalUserTokenAuth
}

func NewAdminLocalUserController(users portrepos.LocalUserRepository, tokens portrepos.APITokenRepository, authService LocalUserTokenAuth) *AdminLocalUserController {
	return &AdminLocalUserController{users: users, tokens: tokens, auth: authService}
}

type createLocalUserRequest struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	Role        string `json:"role"`
}

func (c *AdminLocalUserController) Create(ctx echo.Context) error {
	var req createLocalUserRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	role := entities.Role(req.Role)
	if role == "" {
		role = entities.RoleUser
	}
	actor, authenticated := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !authenticated {
		return echo.NewHTTPError(401)
	}
	user, err := entities.NewLocalUser(req.Username, req.DisplayName, req.Email, role, entities.UserID(actor.StorageIdentity().ActorID))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	user.Version = uuid.NewString()
	g, ok := auth.AuthorizeLocalUser(ctx.Request().Context(), user.ID, auth.LocalUserCreate{User: *user})
	if !ok {
		return echo.NewHTTPError(403)
	}
	if err := c.users.Create(ctx.Request().Context(), g); err != nil {
		if errors.Is(err, entities.ErrLocalUserAlreadyExists) {
			return echo.NewHTTPError(http.StatusConflict, "user already exists")
		}
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to persist user")
	}
	return ctx.JSON(http.StatusCreated, user)
}

func localUserError(err error) error {
	switch {
	case errors.Is(err, entities.ErrLocalUserNotFound), errors.Is(err, entities.ErrLocalUserDeleted):
		return echo.NewHTTPError(404)
	case errors.Is(err, entities.ErrLocalUserDenied):
		return echo.NewHTTPError(403)
	case errors.Is(err, entities.ErrLocalUserConflict), errors.Is(err, entities.ErrInvalidUserStatusTransition):
		return echo.NewHTTPError(409)
	case errors.Is(err, entities.ErrInvalidLocalUserUpdate):
		return echo.NewHTTPError(400)
	default:
		return echo.NewHTTPError(503)
	}
}

func (c *AdminLocalUserController) List(ctx echo.Context) error {
	req := ctx.Request().Context()
	g, ok := auth.AuthorizeLocalUser(req, "", auth.LocalUserList{})
	if !ok {
		return echo.NewHTTPError(403)
	}
	users, err := c.users.List(req, g)
	if err != nil {
		return localUserError(err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"items": users})
}

func (c *AdminLocalUserController) Get(ctx echo.Context) error {
	req := ctx.Request().Context()
	g, ok := auth.AuthorizeLocalUser(req, entities.UserID(ctx.Param("id")), auth.LocalUserRead{})
	if !ok {
		return echo.NewHTTPError(403)
	}
	user, err := c.users.Get(req, g)
	if err != nil {
		return localUserError(err)
	}
	return ctx.JSON(http.StatusOK, user)
}

func (c *AdminLocalUserController) Update(ctx echo.Context) error {
	var body struct {
		DisplayName *string `json:"display_name"`
		Email       *string `json:"email"`
		Expected    string  `json:"expected_version"`
	}
	if ctx.Bind(&body) != nil || body.Expected == "" || (body.DisplayName == nil && body.Email == nil) {
		return echo.NewHTTPError(400)
	}
	op := auth.LocalUserUpdate{Expected: body.Expected}
	if body.DisplayName != nil {
		op.DisplayName = *body.DisplayName
		op.SetDisplayName = true
	}
	if body.Email != nil {
		op.Email = *body.Email
		op.SetEmail = true
	}
	req := ctx.Request().Context()
	g, ok := auth.AuthorizeLocalUser(req, entities.UserID(ctx.Param("id")), op)
	if !ok {
		return echo.NewHTTPError(403)
	}
	user, err := c.users.Update(req, g)
	if err != nil {
		return localUserError(err)
	}
	return ctx.JSON(http.StatusOK, user)
}

func (c *AdminLocalUserController) Delete(ctx echo.Context) error {
	req := ctx.Request().Context()
	g, ok := auth.AuthorizeLocalUser(req, entities.UserID(ctx.Param("id")), auth.LocalUserDelete{})
	if !ok {
		return echo.NewHTTPError(403)
	}
	if err := c.users.Delete(req, g); err != nil {
		return localUserError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

type transitionLocalUserStatusRequest struct {
	Expected string              `json:"expected_version"`
	From     entities.UserStatus `json:"from"`
	To       entities.UserStatus `json:"to"`
}

// TransitionStatus applies an explicit expected-state transition. Routes to
// this controller are admin-only; requiring from makes stale restore attempts
// observable and rejectable instead of silently overwriting a newer state.
func (c *AdminLocalUserController) TransitionStatus(ctx echo.Context) error {
	var req transitionLocalUserStatusRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	allowed := (req.From == entities.UserStatusActive && (req.To == entities.UserStatusSuspended || req.To == entities.UserStatusInactive)) ||
		(req.From == entities.UserStatusSuspended && (req.To == entities.UserStatusActive || req.To == entities.UserStatusInactive))
	if !allowed {
		return echo.NewHTTPError(http.StatusConflict, "invalid user status transition")
	}
	g, ok := auth.AuthorizeLocalUser(ctx.Request().Context(), entities.UserID(ctx.Param("id")), auth.LocalUserTransition{From: req.From, To: req.To, Expected: req.Expected})
	if !ok {
		return echo.NewHTTPError(403)
	}
	user, err := c.users.TransitionStatus(ctx.Request().Context(), g)
	if err != nil {
		return localUserError(err)
	}
	return ctx.JSON(http.StatusOK, user)
}

type createLocalUserTokenRequest struct {
	Permissions []entities.Permission `json:"permissions,omitempty"`
	Name        string                `json:"name"`
	ExpiresIn   string                `json:"expires_in"`
}
type createLocalUserTokenResponse struct {
	Token          APITokenMetadata `json:"token"`
	PlaintextToken string           `json:"plaintext_token"`
}

func localUserPermissions(role entities.Role, p []entities.Permission) []entities.Permission {
	if len(p) == 0 {
		p = []entities.Permission{entities.PermissionSessionCreate, entities.PermissionSessionRead, entities.PermissionSessionUpdate, entities.PermissionSessionDelete}
	}
	if role == entities.RoleAdmin {
		p = append(p, entities.PermissionAdmin)
	}
	return p
}

// Restrict this derived context to a single token repository call chain.
// Keep the issuer for auditing and delegate only the verified local UUID.
func localTokenStorage[Op auth.LocalUserTokenCreate | auth.LocalUserTokenList | auth.LocalUserTokenDelete](ctx context.Context, g auth.LocalUserGrant[Op]) (context.Context, error) {
	id, _, ok := g.Command(ctx)
	actor, authenticated := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || !authenticated {
		return nil, echo.NewHTTPError(http.StatusForbidden)
	}
	return authzscope.WithPrincipal(ctx, authzscope.Principal{ActorID: actor.StorageIdentity().ActorID, DelegatedUserIDs: []string{string(id)}}), nil
}

func (c *AdminLocalUserController) CreateToken(ctx echo.Context) error {
	var req createLocalUserTokenRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	g, ok := auth.AuthorizeLocalUser(ctx.Request().Context(), entities.UserID(ctx.Param("id")), auth.LocalUserTokenCreate{Name: req.Name, ExpiresIn: req.ExpiresIn, Permissions: req.Permissions})
	if !ok {
		return echo.NewHTTPError(403)
	}
	user, err := c.users.ForTokenCreate(ctx.Request().Context(), g)
	if err != nil {
		return localUserError(err)
	}
	if user.Status != entities.UserStatusActive {
		return echo.NewHTTPError(409)
	}
	_, command, valid := g.Command(ctx.Request().Context())
	if !valid {
		return echo.NewHTTPError(403)
	}
	name := strings.TrimSpace(command.Name)
	if name == "" || len([]rune(name)) > 64 {
		return echo.NewHTTPError(http.StatusBadRequest, "name must be 1..64 characters")
	}
	duration := 720 * time.Hour
	if command.ExpiresIn != "" {
		duration, err = time.ParseDuration(command.ExpiresIn)
		if err != nil || duration <= 0 || duration > 8760*time.Hour {
			return echo.NewHTTPError(http.StatusBadRequest, "expires_in must be a positive duration no greater than 8760h")
		}
	}
	id, err := apitoken.GenerateTokenID()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to generate token")
	}
	secret, err := apitoken.GenerateSecret()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to generate token")
	}
	expires := time.Now().UTC().Add(duration)
	actor, authenticated := auth.AuthenticatedPrincipalFromContext(ctx.Request().Context())
	if !authenticated {
		return echo.NewHTTPError(401)
	}
	token := entities.NewAPIToken(id, secret, apitoken.DisplayPrefix(secret), name, entities.APITokenScopeUser, user.ID, "", localUserPermissions(user.Role, command.Permissions), &expires, entities.UserID(actor.StorageIdentity().ActorID))
	storage, err := localTokenStorage(ctx.Request().Context(), g)
	if err != nil {
		return err
	}
	grant, err := auth.GrantAPIToken(storage, entities.PermissionLocalUserTokenCreate, entities.UserID(ctx.Param("id")), "", "")
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	if err := apitokenuc.CreateGranted(storage, c.tokens, grant, entities.PermissionLocalUserTokenCreate, token); err != nil {
		if errors.Is(err, auth.ErrAPITokenDenied) {
			return echo.NewHTTPError(http.StatusForbidden, "requested permissions exceed caller permissions")
		}
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to persist api token")
	}
	if c.auth != nil {
		_ = c.auth.LoadAPIToken(ctx.Request().Context(), token)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusCreated, createLocalUserTokenResponse{Token: toMetadata(*token), PlaintextToken: secret})
}

func (c *AdminLocalUserController) ListTokens(ctx echo.Context) error {
	id := entities.UserID(ctx.Param("id"))
	g, ok := auth.AuthorizeLocalUser(ctx.Request().Context(), id, auth.LocalUserTokenList{})
	if !ok {
		return echo.NewHTTPError(403)
	}
	if _, err := c.users.ForTokenList(ctx.Request().Context(), g); err != nil {
		return localUserError(err)
	}
	storage, err := localTokenStorage(ctx.Request().Context(), g)
	if err != nil {
		return err
	}
	grant, err := auth.GrantAPIToken(storage, entities.PermissionLocalUserTokenList, id, "", "")
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	tokens, err := c.tokens.ListByOwner(storage, id)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to list api tokens")
	}
	tokens, err = grant.Filter(storage, entities.PermissionLocalUserTokenList, tokens)
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	items := make([]*APITokenMetadata, 0, len(tokens))
	for _, t := range tokens {
		items = append(items, toMetadataPtr(t))
	}
	return ctx.JSON(http.StatusOK, &APITokenListResponse{Items: items})
}

func (c *AdminLocalUserController) DeleteToken(ctx echo.Context) error {
	id := entities.UserID(ctx.Param("id"))
	g, ok := auth.AuthorizeLocalUser(ctx.Request().Context(), id, auth.LocalUserTokenDelete{TokenID: ctx.Param("tokenId")})
	if !ok {
		return echo.NewHTTPError(403)
	}
	if _, err := c.users.ForTokenDelete(ctx.Request().Context(), g); err != nil && !errors.Is(err, entities.ErrLocalUserDeleted) {
		return localUserError(err)
	}
	_, op, valid := g.Command(ctx.Request().Context())
	if !valid {
		return echo.NewHTTPError(403)
	}
	storage, err := localTokenStorage(ctx.Request().Context(), g)
	if err != nil {
		return err
	}
	grant, err := auth.GrantAPIToken(storage, entities.PermissionLocalUserTokenDelete, id, "", op.TokenID)
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	token, err := c.tokens.GetByID(storage, op.TokenID)
	if err != nil || token.Scope() != entities.APITokenScopeUser || token.UserID() != id {
		return echo.NewHTTPError(http.StatusNotFound, "api token not found")
	}
	revocation, ok := grant.Revoke(storage, token)
	if !ok {
		return echo.NewHTTPError(http.StatusNotFound, "api token not found")
	}
	if err := apitokenuc.DeleteGranted(storage, c.tokens, revocation, token); err != nil {
		if errors.Is(err, entities.ErrAPITokenConflict) {
			return echo.NewHTTPError(http.StatusConflict, "token changed")
		}
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to delete api token")
	}
	if svc, ok := c.auth.(interface{ RevokeAPIToken(string) }); ok {
		svc.RevokeAPIToken(token.Secret())
	}
	return ctx.NoContent(http.StatusNoContent)
}
