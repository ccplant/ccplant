package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const browserSessionPrefix = "login-"
const browserSessionLabel = "agentapi.ccplant.io/browser-session"

// Store only the public login result and identity binding. Neither the bearer
// token nor the OAuth access/refresh tokens belong in session records.
type browserSession struct {
	User      OAuthUserResponse
	Binding   controllers.GitHubLoginBinding
	ExpiresAt time.Time
}

func browserSessionID(token string) string {
	hash := sha256.Sum256([]byte(token))
	return browserSessionPrefix + hex.EncodeToString(hash[:])
}

func browserSecretName(id string) string {
	digest := sha256.Sum256([]byte(id))
	return "browser-session-" + hex.EncodeToString(digest[:])
}

func (s *Server) issueBrowserToken(c echo.Context, login *auth.UserContext, connectionID string) error {
	if login.GitHubUser == nil || login.GitHubUser.ID <= 0 || login.UserID == "" || connectionID == "" {
		return echo.ErrUnauthorized
	}
	ctx := c.Request().Context()
	identity, err := s.router.handlers.githubConnectionsController.BindLogin(ctx, connectionID, login.GitHubUser.ID, login.UserID)
	if err != nil {
		return echo.ErrUnauthorized.WithInternal(err)
	}
	var entropy [32]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return echo.ErrInternalServerError
	}
	token := auth.BrowserTokenPrefix + base64.RawURLEncoding.EncodeToString(entropy[:])
	id := browserSessionID(token)
	record := browserSession{User: *publicOAuthUser(login), Binding: identity, ExpiresAt: time.Now().UTC().Add(24 * time.Hour)}
	data, err := json.Marshal(record)
	if err != nil {
		return echo.ErrInternalServerError.WithInternal(err)
	}
	_, err = s.persistenceClient.CoreV1().Secrets(s.namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: browserSecretName(id), Labels: map[string]string{browserSessionLabel: "true"}},
		Data:       map[string][]byte{"record.json": data},
	}, metav1.CreateOptions{})
	if err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, OAuthSessionResponse{SessionID: id, AccessToken: token, TokenType: "Bearer", ExpiresAt: record.ExpiresAt, User: &record.User})
}

func (s *Server) loadBrowserSession(ctx context.Context, id string) (*browserSession, error) {
	if !strings.HasPrefix(id, browserSessionPrefix) || len(id) != len(browserSessionPrefix)+64 || s.persistenceClient == nil {
		return nil, echo.ErrUnauthorized
	}
	item, err := s.persistenceClient.CoreV1().Secrets(s.namespace).Get(ctx, browserSecretName(id), metav1.GetOptions{})
	if err != nil {
		return nil, echo.ErrUnauthorized
	}
	var rec browserSession
	if item.Labels[browserSessionLabel] != "true" || json.Unmarshal(item.Data["record.json"], &rec) != nil || !time.Now().Before(rec.ExpiresAt) || rec.User.GitHubUser == nil || rec.Binding.IdentityID == "" || rec.Binding.GitHubID != rec.User.GitHubUser.ID {
		return nil, echo.ErrUnauthorized
	}
	return &rec, nil
}

func (s *Server) validateBrowserToken(ctx context.Context, token string) (*entities.User, *auth.CredentialContext, error) {
	cfg := s.GetConfig().Auth.GitHub
	if cfg == nil || !cfg.Enabled || !strings.HasPrefix(token, auth.BrowserTokenPrefix) {
		return nil, nil, echo.ErrUnauthorized
	}
	rec, err := s.loadBrowserSession(ctx, browserSessionID(token))
	if err != nil {
		return nil, nil, err
	}
	controller := s.router.handlers.githubConnectionsController
	info := rec.User.GitHubUser
	if controller.ValidateLogin(ctx, rec.Binding, rec.User.UserID) != nil {
		return nil, nil, echo.ErrUnauthorized
	}
	service, ok := s.container.AuthService.(*services.SimpleAuthService)
	if !ok {
		return nil, nil, echo.ErrUnauthorized
	}
	user, err := service.GitHubSessionUser(ctx, &auth.UserContext{UserID: rec.User.UserID, GitHubUser: info, Role: rec.User.Role, Permissions: rec.User.Permissions})
	if err != nil {
		return nil, nil, err
	}
	credential := &auth.CredentialContext{Kind: auth.CredentialKindAPIKey, Provider: "github", ConnectionID: rec.Binding.ConnectionID}
	credential.ResolveGitHubToken = func(ctx context.Context) (string, error) {
		return controller.LoginAccessToken(ctx, rec.Binding, rec.User.UserID)
	}
	return user, credential, nil
}

func (s *Server) logoutBrowser(c echo.Context, id string) error {
	ctx := c.Request().Context()
	if _, err := s.loadBrowserSession(ctx, id); err != nil {
		return err
	}
	if err := s.persistenceClient.CoreV1().Secrets(s.namespace).Delete(ctx, browserSecretName(id), metav1.DeleteOptions{}); err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	return c.JSON(http.StatusOK, map[string]string{"message": "Successfully logged out"})
}

// The login has a fixed lifetime. A session ID alone must not extend grants.
func (s *Server) refreshBrowser(c echo.Context, id string) error {
	rec, err := s.loadBrowserSession(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, OAuthTokenResponse{ExpiresAt: rec.ExpiresAt, User: &rec.User})
}

func (s *Server) deleteExpiredBrowserSessions(now time.Time) {
	if s.persistenceClient == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := s.persistenceClient.CoreV1().Secrets(s.namespace)
	items, err := store.List(ctx, metav1.ListOptions{LabelSelector: browserSessionLabel + "=true"})
	if err != nil {
		return
	}
	for _, item := range items.Items {
		var rec browserSession
		if strings.HasPrefix(item.Name, "browser-session-") && json.Unmarshal(item.Data["record.json"], &rec) == nil && !rec.ExpiresAt.IsZero() && !now.Before(rec.ExpiresAt) {
			_ = store.Delete(ctx, item.Name, metav1.DeleteOptions{})
		}
	}
}
