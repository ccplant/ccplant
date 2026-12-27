package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionallocation"
	"github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

func RequireCredentialPermission(op entities.Permission) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
			if !ok {
				return echo.NewHTTPError(http.StatusUnauthorized)
			}
			if !actor.HasPermission(op) {
				return echo.NewHTTPError(http.StatusForbidden)
			}
			return next(c)
		}
	}
}

type credentialGrantKey struct{}
type CredentialGrant struct {
	actor     AuthenticatedPrincipal
	owner     string
	operation entities.Permission
	version   string
}

func credentialOwnerAllowed(actor AuthenticatedPrincipal, owner string) bool {
	if actor.snapshot == nil || owner == "" {
		return false
	}
	p := actor.snapshot.storage
	return p.Admin || (!actor.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(owner), authzscope.UserScope(p.UserID))) || authzscope.AllowsTeamMembership(owner, p.TeamIDs)
}

func AuthorizeCredentials(ctx context.Context, owner string, op entities.Permission) (CredentialGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !slices.Contains(entities.CredentialPermissions(), op) || !actor.HasPermission(op) {
		return CredentialGrant{}, false
	}
	delegated := op == entities.PermissionCredentialsUse && owner != "" && slices.Contains(actor.snapshot.storage.DelegatedUserIDs, owner)
	if !credentialOwnerAllowed(actor, owner) && !delegated {
		return CredentialGrant{}, false
	}
	return CredentialGrant{actor: actor, owner: owner, operation: op}, true
}

func (g CredentialGrant) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, credentialGrantKey{}, g)
}

func CredentialGranted(ctx context.Context, owner string, op entities.Permission) bool {
	grant, ok := ctx.Value(credentialGrantKey{}).(CredentialGrant)
	if !ok {
		return false
	}
	current, ok := AuthorizeCredentials(ctx, owner, op)
	current.version = grant.version
	return ok && current == grant
}

// AtVersion restricts the authorized mutation to the caller's observed record.
func (g CredentialGrant) AtVersion(version string) CredentialGrant {
	g.version = version
	return g
}

func CredentialVersionMatches(ctx context.Context, current string) bool {
	grant, ok := ctx.Value(credentialGrantKey{}).(CredentialGrant)
	return ok && (grant.version == "" || grant.version == current)
}

// CredentialRuntimeContext never infers authority from the owner string.
func CredentialRuntimeContext(ctx context.Context, owner string) context.Context {
	grant, _ := AuthorizeCredentials(ctx, owner, entities.PermissionCredentialsUse)
	return grant.Bind(ctx)
}

// WithCredentialAllocation consumes a claimed allocation at the worker entry.
// Only the selected credential sources may be used, never the entire team set.
func WithCredentialAllocation(ctx context.Context, allocation *sessionallocation.AllocationRequest) context.Context {
	if _, ok := AuthenticatedPrincipalFromContext(ctx); ok || allocation == nil || allocation.Status != sessionallocation.StatusAllocating || allocation.SessionID == "" || allocation.Request == nil {
		return ctx
	}
	req := allocation.Request
	if req.UserID == "" {
		return ctx
	}
	if !req.OmitUserFiles && (req.Scope == "" || req.Scope == entities.ScopeUser) {
		ctx = context.WithValue(ctx, userFileAllocationKey{}, &userFileAllocation{allocation.SessionID, req.UserID})
	}
	p := authzscope.Principal{ActorID: allocation.SessionID}
	switch req.CredentialSource {
	case "session_user":
		p.UserID = req.UserID
	case "triggered_user", "github_sender":
		p.UserID = req.TriggeredUserID
		if req.Scope == entities.ScopeTeam {
			p.TeamIDs = []string{req.TeamID}
		}
	case "team":
		team := req.TeamID
		if team == "" {
			team = req.SettingsTeamID
		}
		p.TeamIDs = []string{team}
	case "":
		if req.SettingsTeamID != "" {
			p.TeamIDs = []string{req.SettingsTeamID}
		} else if req.Scope == "" || req.Scope == entities.ScopeUser {
			p.UserID = req.UserID
		}
	default:
		return ctx
	}
	return withAuthenticatedPrincipal(ctx, p, entities.PermissionCredentialsUse)
}

func credentialWriteContext(ctx context.Context, id, owner string) (context.Context, bool) {
	if _, ok := AuthenticatedPrincipalFromContext(ctx); ok || id == "" || owner == "" || ctx.Err() != nil {
		return ctx, false
	}
	ctx = withAuthenticatedPrincipal(ctx, authzscope.Principal{ActorID: id, UserID: owner}, entities.PermissionCredentialsWrite)
	grant, ok := AuthorizeCredentials(ctx, owner, entities.PermissionCredentialsWrite)
	return grant.Bind(ctx), ok
}

func validCredentialToken(token string, hash []byte) bool {
	sum := sha256.Sum256([]byte(token))
	return token != "" && subtle.ConstantTimeCompare(sum[:], hash) == 1
}

// The atomic worker transition returned this reserved attempt.
func CredentialAttemptContext(ctx context.Context, attempt *codexauth.Attempt, id, token string) (context.Context, bool) {
	if attempt == nil || attempt.ID != id || !attempt.Finalizing || attempt.UserID == "" || !validCredentialToken(token, attempt.TokenHash) {
		return ctx, false
	}
	return credentialWriteContext(ctx, attempt.ID, attempt.CredentialName)
}

type CredentialSession interface {
	ValidateSessionControlToken(string, string) bool
	GetSession(string) entities.Session
}

func CredentialSessionContext(ctx context.Context, manager CredentialSession, id, token, syncID string) (context.Context, string, bool) {
	if manager == nil || id == "" || token == "" || !manager.ValidateSessionControlToken(id, token) {
		return ctx, "", false
	}
	session := manager.GetSession(id)
	if session == nil || session.ID() != id || session.UserID() == "" {
		return ctx, "", false
	}
	owner := session.UserID()
	if resolver, ok := manager.(interface {
		ManagedFileSyncOwner(context.Context, string, string) (string, error)
	}); ok {
		var err error
		owner, err = resolver.ManagedFileSyncOwner(ctx, id, syncID)
		if err != nil {
			return ctx, "", false
		}
	}
	bound, ok := credentialWriteContext(ctx, id, owner)
	return managedFileRuntime(bound), owner, ok
}

type CredentialRoute interface {
	CredentialRouteOwner(managerID, sessionID string) string
}

func CredentialManagerContext(ctx context.Context, manager *sessionrunner.Manager, route CredentialRoute, id, token string) (context.Context, bool) {
	if manager == nil || manager.ID == "" || route == nil || id == "" {
		return ctx, false
	}
	hash, err := hex.DecodeString(manager.ConnectionTokenHash)
	if err != nil || !validCredentialToken(token, hash) {
		return ctx, false
	}
	bound, ok := credentialWriteContext(ctx, id, route.CredentialRouteOwner(manager.ID, id))
	return managedFileRuntime(bound), ok
}

// CredentialOwnerMatches checks the original name before using a lossy storage key.
// Historical Secrets may have only a label, or only a canonical DNS name.
func CredentialOwnerMatches(owner string, annotations, labels map[string]string) bool {
	const key = "agentapi.proxy/credentials-name"
	if original := annotations[key]; original != "" {
		return original == owner
	}
	if label := labels[key]; label != "" {
		return label == owner
	}
	return len(owner) > 0 && len(owner) <= 253-len("agentapi-agent-files-") && canonicalCredentialOwner.MatchString(owner)
}

var canonicalCredentialOwner = regexp.MustCompile("^[a-z0-9]+(-[a-z0-9]+)*$")
