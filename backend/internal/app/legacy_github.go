package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// Existing ccplant sessions continue to work during a rollback. Only the
// explicit compatibility mode can authenticate a GitHub bearer credential.
func (s *Server) validateLoginToken(ctx context.Context, token string) (*entities.User, *auth.CredentialContext, error) {
	if strings.HasPrefix(token, auth.BrowserTokenPrefix) {
		return s.validateBrowserToken(ctx, token)
	}
	cfg := s.GetConfig().Auth.GitHub
	if cfg == nil || !cfg.Enabled || !cfg.AllowLegacyTokens || !auth.IsLegacyGitHubToken(token) {
		return nil, nil, echo.ErrUnauthorized
	}
	controller := s.router.handlers.githubConnectionsController
	service, ok := s.container.AuthService.(*services.SimpleAuthService)
	if controller == nil || !ok || s.githubProvider == nil {
		return nil, nil, echo.ErrUnauthorized
	}
	provider := s.githubProvider
	connectionID := ""
	if auth.IsGitHubConnectionCredential(token) {
		resolved, err := controller.ResolveGitHubConnectionCredential(ctx, token)
		if err != nil {
			return nil, nil, echo.ErrUnauthorized
		}
		connectionID, token = resolved.ConnectionID, resolved.AccessToken
		connectionConfig := cfg.ForConnection(connectionID, resolved.APIURL)
		provider = auth.NewGitHubAuthProvider(&connectionConfig)
	}
	login, err := provider.Authenticate(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	if login == nil || login.GitHubUser == nil || login.GitHubUser.ID <= 0 {
		return nil, nil, echo.ErrUnauthorized
	}
	if connectionID == "" {
		login.UserID, err = controller.ResolveApplicationUserIDForGitHubUser(ctx, login.GitHubUser.ID, login.GitHubUser.Login)
	} else {
		login.UserID, _, err = controller.ResolveApplicationUserForExternalIdentity(ctx, connectionID, login.GitHubUser.ID)
	}
	if err != nil {
		return nil, nil, echo.ErrUnauthorized
	}
	user, err := service.GitHubSessionUser(ctx, login)
	if err != nil {
		return nil, nil, err
	}
	return user, &auth.CredentialContext{Kind: auth.CredentialKindGitHub, Provider: "github", ConnectionID: connectionID, LegacyGitHubToken: token, ResolveGitHubToken: func(context.Context) (string, error) { return token, nil }}, nil
}

func (s *Server) issueLegacyGitHubSession(c echo.Context, login *auth.UserContext) error {
	now := time.Now()
	session := &OAuthSession{ID: uuid.NewString(), UserContext: login, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
	s.oauthSessions.Store(session.ID, session)
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, OAuthSessionResponse{SessionID: session.ID, AccessToken: login.AccessToken, TokenType: "Bearer", ExpiresAt: session.ExpiresAt, User: publicOAuthUser(login), LegacyGitHubToken: true})
}
