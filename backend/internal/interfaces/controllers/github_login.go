package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	corev1 "k8s.io/api/core/v1"
)

// Namespace the built-in OAuth connection by its configured API endpoint.
// Changing GitHub hosts must never send a previous host's token to the new one.
func (c *GitHubConnectionsController) builtInLoginID() string {
	digest := sha256.Sum256([]byte(c.builtInAPIURL))
	return "builtin-" + hex.EncodeToString(digest[:16])
}

// StoreBuiltInLogin preserves the legacy application owner while storing the
// OAuth grant like other linked identities, separately from any GitHub App.
func (c *GitHubConnectionsController) StoreBuiltInLogin(ctx context.Context, login *auth.UserContext) (string, error) {
	if !c.encryptedStorage || login == nil || login.GitHubUser == nil || login.GitHubUser.ID <= 0 || login.AccessToken == "" {
		return "", echo.ErrServiceUnavailable
	}
	g := login.GitHubUser
	principal, err := c.ResolvePrincipalIDForGitHubUser(ctx, g.ID)
	if err != nil {
		return "", err
	}
	id := c.builtInLoginID()
	now := time.Now().UTC()
	_, err = c.linkIdentity(ctx, githubIdentity{ID: uuid.NewString(), PrincipalID: principal, ConnectionID: id, GitHubUserID: g.ID, Login: g.Login, CreatedAt: now, UpdatedAt: now}, login.AccessToken, nil)
	return id, err
}

// GitHubLoginBinding pins the provider, identity and application principal
// while allowing rotation of the access token on the same identity.
type GitHubLoginBinding struct {
	ConnectionID, APIURL, IdentityID, PrincipalID, Subject string
	GitHubID                                               int64
}

func (c *GitHubConnectionsController) BindLogin(ctx context.Context, connectionID string, githubID int64, userID string) (GitHubLoginBinding, error) {
	var identity githubIdentity
	connection, _, _, err := c.loadConnection(ctx, connectionID)
	if err != nil || !connection.Enabled || connection.TestMode {
		return GitHubLoginBinding{}, echo.ErrUnauthorized
	}
	if _, err = c.loadObject(ctx, identitySecretName(connectionID, githubID), &identity); err != nil || identity.ID == "" || identity.ConnectionID != connectionID || identity.GitHubUserID != githubID {
		return GitHubLoginBinding{}, echo.ErrUnauthorized
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return GitHubLoginBinding{}, err
	}
	for _, p := range principals {
		if p.ID == identity.PrincipalID && applicationUserID(p) == userID && p.InternalUserID != "" {
			return GitHubLoginBinding{ConnectionID: connectionID, APIURL: connection.APIURL, IdentityID: identity.ID, PrincipalID: p.ID, Subject: p.InternalUserID, GitHubID: githubID}, nil
		}
	}
	return GitHubLoginBinding{}, echo.ErrUnauthorized
}

func (b GitHubLoginBinding) identity() githubIdentity {
	return githubIdentity{ID: b.IdentityID, ConnectionID: b.ConnectionID, GitHubUserID: b.GitHubID, PrincipalID: b.PrincipalID}
}

// Revalidate by key so normal API requests never need to scan all identities.
func (c *GitHubConnectionsController) loginSecret(ctx context.Context, b GitHubLoginBinding, userID string) (*corev1.Secret, error) {
	connection, _, _, err := c.loadConnection(ctx, b.ConnectionID)
	if err != nil || !connection.Enabled || connection.TestMode || connection.APIURL != b.APIURL {
		return nil, echo.ErrUnauthorized
	}
	principal, err := c.loadPrincipal(ctx, b.Subject)
	if err != nil || principal.ID != b.PrincipalID || applicationUserID(principal) != userID {
		return nil, echo.ErrUnauthorized
	}
	return c.loadMatchingGitHubIdentity(ctx, b.identity())
}

func (c *GitHubConnectionsController) ValidateLogin(ctx context.Context, b GitHubLoginBinding, userID string) error {
	_, err := c.loginSecret(ctx, b, userID)
	return err
}

func (c *GitHubConnectionsController) LoginAccessToken(ctx context.Context, b GitHubLoginBinding, userID string) (string, error) {
	target := githubUseTarget{purpose: "login", connection: b.ConnectionID, principal: b.PrincipalID}
	grant, err := authorizeGitHubUse(ctx, nil, target)
	if err != nil || grant.actor.StorageIdentity().ActorID != userID {
		return "", echo.ErrForbidden
	}
	secret, err := c.loginSecret(ctx, b, userID)
	if err != nil || !grant.matches(ctx, target) {
		return "", echo.ErrForbidden
	}
	return c.resolveIdentityAccessToken(ctx, b.identity(), secret)
}
