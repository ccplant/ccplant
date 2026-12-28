package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type githubOAuthGrant struct {
	request                      *githubCallback
	namespace, mode, id, version string
	state                        githubOAuthState
}
type githubCallback struct{ ctx context.Context }

func (c *GitHubConnectionsController) authorizeCallback(r *githubCallback, id, mode string) (githubOAuthGrant, error) {
	var state githubOAuthState
	secret, err := c.loadObject(r.ctx, stateSecretName(id), &state)
	validSubject := mode == "login" && state.PrincipalID == "" && state.InternalUserID == "" ||
		mode == "link" && state.PrincipalID != "" && state.InternalUserID != ""
	if err != nil || id == "" || state.ID != id || secret.Name != stateSecretName(id) || secret.Labels[githubOAuthStateLabel] != "true" || state.ConnectionID == "" || state.Mode != mode || !state.ExpiresAt.After(time.Now()) ||
		!validSubject {
		return githubOAuthGrant{}, echo.NewHTTPError(400, "OAuth state is invalid or expired")
	}
	return githubOAuthGrant{r, c.namespace, mode, id, secret.ResourceVersion, state}, nil
}

func (c *GitHubConnectionsController) consumeCallback(r *githubCallback, g githubOAuthGrant, id, mode string) (githubOAuthState, error) {
	if r == nil || r != g.request || r.ctx.Err() != nil || g.namespace != c.namespace || id != g.id || mode != g.mode || !g.state.ExpiresAt.After(time.Now()) {
		return githubOAuthState{}, echo.ErrForbidden
	}
	err := c.client.CoreV1().Secrets(c.namespace).Delete(r.ctx, stateSecretName(id), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &g.version}})
	if err != nil {
		return githubOAuthState{}, echo.NewHTTPError(409, "OAuth state has already been used")
	}
	return g.state, nil
}

type githubCleanupGrant struct {
	worker    serviceauth.Principal
	namespace string
	before    time.Time
}

func (g githubCleanupGrant) allows(ctx context.Context, namespace string) bool {
	return namespace != "" && namespace == g.namespace && g.worker.Kind() == serviceauth.Worker && g.worker.Matches(ctx)
}

func (c *GitHubConnectionsController) deleteExpiredLease(ctx context.Context, g githubCleanupGrant, secret corev1.Secret) error {
	var lease githubBrokerLease
	if json.Unmarshal(secret.Data["record.json"], &lease) != nil {
		return echo.ErrForbidden
	}
	if !g.allows(ctx, c.namespace) || secret.Namespace != c.namespace || secret.Labels[githubBrokerLeaseLabel] != "true" || !strings.HasPrefix(secret.Name, "github-broker-") || lease.ExpiresAt.IsZero() || lease.ExpiresAt.After(g.before) {
		return echo.ErrForbidden
	}
	return c.client.CoreV1().Secrets(c.namespace).Delete(ctx, secret.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &secret.ResourceVersion}})
}

type githubUseTarget struct {
	purpose, connection, session, repository, repositories, principal string
}
type githubUseGrant struct {
	actor  auth.AuthenticatedPrincipal
	target githubUseTarget
}

func authorizeGitHubUse(ctx context.Context, user *entities.User, target githubUseTarget) (githubUseGrant, error) {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || user != nil && string(user.ID()) != actor.StorageIdentity().ActorID {
		return githubUseGrant{}, echo.ErrForbidden
	}
	g := githubUseGrant{actor, target}
	if !g.matches(ctx, target) {
		return githubUseGrant{}, echo.ErrForbidden
	}
	return g, nil
}
func (g githubUseGrant) matches(ctx context.Context, target githubUseTarget) bool {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	p, present := authzscope.FromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	return ok && present && !service && ctx.Err() == nil && actor == g.actor && actor.StorageIdentity().ActorID == p.ActorID && target == g.target && githubUseAllowed(ctx, actor, target)
}

func (c *GitHubConnectionsController) createBrokerLease(ctx context.Context, g githubUseGrant, token string, lease githubBrokerLease) error {
	target := brokerTarget(lease)
	if lease.SessionID == "" || !g.matches(ctx, target) || lease.TokenHash != brokerLeaseTokenHash(token) {
		return echo.ErrForbidden
	}
	if lease.ConnectionID == "" {
		// A pattern-only lease can use only the installations present at issuance.
		connections, err := c.listConnections(ctx)
		if err != nil {
			return err
		}
		lease.Routes = map[string]githubLeaseRoute{}
		for _, conn := range connections {
			if conn.Enabled && conn.GitHubApp != nil && conn.GitHubApp.AppID > 0 && c.githubAppPrivateKeyConfigured(ctx, conn.ID) {
				lease.Routes[conn.ID] = githubLeaseRoute{conn.CreatedAt, conn.resourceVersion}
			}
		}
	} else {
		current, _, version, err := c.loadConnection(ctx, lease.ConnectionID)
		if err != nil || !current.Enabled || lease.ConnectionCreatedAt == nil || !lease.ConnectionCreatedAt.Equal(current.CreatedAt) || version != lease.ConnectionVersion {
			return errors.New("GitHub connection changed before broker lease creation")
		}
	}
	if !g.matches(ctx, target) {
		return echo.ErrForbidden
	}
	return c.createObject(ctx, brokerLeaseSecretName(token), githubBrokerLeaseLabel, lease, map[string]string{"agentapi.ccplant.io/session-id-hash": shortHash(lease.SessionID)})
}

type githubLeaseRoute struct {
	CreatedAt time.Time `json:"created_at"`
	Version   string    `json:"version"`
}

func (lease githubBrokerLease) accepts(connection githubConnection) bool {
	if lease.ConnectionID == "" {
		route, ok := lease.Routes[connection.ID]
		return ok && route.CreatedAt.Equal(connection.CreatedAt) && route.Version == connection.resourceVersion
	}
	return lease.ConnectionID == connection.ID && (lease.ConnectionCreatedAt == nil || lease.ConnectionCreatedAt.Equal(connection.CreatedAt)) && (lease.ConnectionVersion == "" || lease.ConnectionVersion == connection.resourceVersion)
}

func githubUseAllowed(ctx context.Context, actor auth.AuthenticatedPrincipal, t githubUseTarget) bool {
	if automation, ok := ctx.Value(githubAutomationKey{}).(githubAutomation); ok {
		return actor == automation.actor && automation.validate(ctx, t)
	}
	return actor.HasPermission(entities.PermissionGitHubUse)
}

func brokerTarget(lease githubBrokerLease) githubUseTarget {
	repos, _ := json.Marshal(lease.Repositories)
	return githubUseTarget{"broker", lease.ConnectionID, lease.SessionID, lease.Repository, string(repos), lease.PrincipalID}
}

// Issued by the session lifecycle after resolving the affected session.
type githubRevocation struct {
	context.Context
	session string
}

// A provider round trip can outlive the state or race with connection changes.
func (c *GitHubConnectionsController) callbackCurrent(call *githubCallback, grant githubOAuthGrant, mode string, connection githubConnection, version string) bool {
	if call == nil || call != grant.request || call.ctx.Err() != nil || grant.namespace != c.namespace || grant.mode != mode || grant.state.ConnectionID != connection.ID || !grant.state.ExpiresAt.After(time.Now()) {
		return false
	}
	current, _, currentVersion, err := c.loadConnection(call.ctx, connection.ID)
	return err == nil && current.Enabled && !current.TestMode && currentVersion == version && current.CreatedAt.Equal(connection.CreatedAt)
}
