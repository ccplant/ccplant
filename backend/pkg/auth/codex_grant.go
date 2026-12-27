package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"slices"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/codexauth"
)

type codexGrantKey struct{}

// CodexGrant also carries Antigravity operations through the shared attempt
// engine. The provider is checked at every store and dispatch boundary.
type CodexGrant struct {
	inputVersion                          int64
	provider                              string
	input                                 string
	actor                                 AuthenticatedPrincipal
	op                                    entities.Permission
	id, owner, scope, credential, manager string
	digest                                []byte
	expires                               time.Time
}

const (
	workerInput     entities.Permission = "worker:antigravity_input"
	workerChallenge entities.Permission = "worker:codex_challenge"
	workerResult    entities.Permission = "worker:codex_result"
)

func AuthorizeCodex(ctx context.Context, op entities.Permission, owner, id, scope, credential, manager string) (context.Context, bool) {
	return authorizeAttempt(ctx, "codex", entities.CodexPermissions(), op, owner, id, scope, credential, manager)
}
func AuthorizeAntigravity(ctx context.Context, op entities.Permission, owner, id, scope, credential, manager string) (context.Context, bool) {
	return authorizeAttempt(ctx, "antigravity", entities.AntigravityPermissions(), op, owner, id, scope, credential, manager)
}
func authorizeAttempt(ctx context.Context, provider string, permissions []entities.Permission, op entities.Permission, owner, id, scope, credential, manager string) (context.Context, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !slices.Contains(permissions, op) || !actor.HasPermission(op) || owner == "" || owner != actor.snapshot.storage.ActorID {
		return ctx, false
	}
	g := CodexGrant{provider: provider, actor: actor, op: op, owner: owner, id: id, scope: scope, credential: credential, manager: manager}
	switch op {
	case entities.PermissionCodexCreate, entities.PermissionCodexConfig, entities.PermissionAntigravityCreate, entities.PermissionAntigravityConfig:
		if !g.scopeAllowed(scope, credential) {
			return ctx, false
		}
	case entities.PermissionCodexRead, entities.PermissionCodexCancel, entities.PermissionAntigravityRead, entities.PermissionAntigravityCancel, entities.PermissionAntigravityInput:
		if id == "" {
			return ctx, false
		}
	}
	return context.WithValue(ctx, codexGrantKey{}, g), true
}
func (g CodexGrant) scopeAllowed(scope, credential string) bool {
	p := g.actor.snapshot.storage
	switch scope {
	case "user":
		return !g.actor.snapshot.teamOnly && authzscope.Allows(authzscope.UserScope(credential), authzscope.UserScope(g.owner))
	case "team":
		return credential != "" && (p.Admin || authzscope.AllowsTeamMembership(credential, p.TeamIDs))
	}
	return false
}

// A worker lookup is only a candidate until its digest matches the selected row.
func CodexWorkerLookup(ctx context.Context, id, token string, result bool) context.Context {
	op := workerChallenge
	if result {
		op = workerResult
	}
	return attemptWorkerLookup(ctx, "codex", id, token, op)
}

type AntigravityWorkerOperation uint8

const (
	AntigravityChallenge AntigravityWorkerOperation = iota + 1
	AntigravityResult
	AntigravityInput
)

func AntigravityWorkerLookup(ctx context.Context, id, token string, operation AntigravityWorkerOperation) context.Context {
	var op entities.Permission
	switch operation {
	case AntigravityChallenge:
		op = workerChallenge
	case AntigravityResult:
		op = workerResult
	case AntigravityInput:
		op = workerInput
	default:
		return ctx
	}
	return attemptWorkerLookup(ctx, "antigravity", id, token, op)
}
func attemptWorkerLookup(ctx context.Context, provider, id, token string, op entities.Permission) context.Context {
	if token == "" || id == "" {
		return ctx
	}
	sum := sha256.Sum256([]byte(token))
	return context.WithValue(ctx, codexGrantKey{}, CodexGrant{provider: provider, op: op, id: id, digest: sum[:]})
}
func codexGrant(ctx context.Context) (CodexGrant, bool) {
	g, ok := ctx.Value(codexGrantKey{}).(CodexGrant)
	if !ok || ctx.Err() != nil {
		return CodexGrant{}, false
	}
	if g.op == workerChallenge || g.op == workerResult || g.op == workerInput {
		return g, true
	}
	p, ok := AuthenticatedPrincipalFromContext(ctx)
	return g, ok && p == g.actor
}
func CodexActiveAllowed(ctx context.Context, name string) bool {
	g, ok := codexGrant(ctx)
	return ok && g.creating() && g.credential == name
}
func CodexLatestAllowed(ctx context.Context, user string) bool {
	g, ok := codexGrant(ctx)
	return ok && g.op == entities.PermissionCodexExchange && g.owner == user
}
func (g CodexGrant) matches(a *codexauth.Attempt) bool {
	if a == nil || a.ID == "" || a.ID != g.id || a.UserID == "" {
		return false
	}
	if !g.expires.IsZero() && (g.manager != a.ManagerID || g.credential != a.CredentialName || g.owner != a.UserID || g.scope != a.Scope || !g.expires.Equal(a.ExpiresAt)) {
		return false
	}
	if g.op == workerChallenge || g.op == workerResult || g.op == workerInput {
		return subtle.ConstantTimeCompare(g.digest, a.TokenHash) == 1
	}
	scope := a.Scope
	if scope == "" {
		scope = "user"
		if a.CredentialName != a.UserID {
			scope = "team"
		}
	}
	return g.owner == a.UserID && g.scopeAllowed(scope, a.CredentialName)
}
func CodexReadAllowed(ctx context.Context, a *codexauth.Attempt) bool {
	g, ok := codexGrant(ctx)
	return ok && !g.config() && g.matches(a)
}

// Bind once after selecting the actual attempt, before any conditional update.
func BindCodexAttempt(ctx context.Context, a *codexauth.Attempt) (context.Context, bool) {
	g, ok := codexGrant(ctx)
	if !ok || a == nil || a.ExpiresAt.IsZero() || g.config() {
		return ctx, false
	}
	if g.creating() && (a.CredentialName != g.credential || a.Scope != g.scope || a.ManagerID != g.manager) {
		return ctx, false
	}
	if g.id == "" && (g.op == entities.PermissionCodexExchange || g.creating()) {
		g.id = a.ID
	}
	if !g.matches(a) {
		return ctx, false
	}
	g.owner, g.manager, g.scope, g.credential, g.expires = a.UserID, a.ManagerID, a.Scope, a.CredentialName, a.ExpiresAt
	g.digest = slices.Clone(a.TokenHash)
	g.inputVersion = a.InputVersion
	return context.WithValue(ctx, codexGrantKey{}, g), true
}
func CodexCreateAllowed(ctx context.Context, a *codexauth.Attempt) bool {
	g, ok := codexGrant(ctx)
	return ok && g.creating() && g.matches(a) && time.Now().Before(g.expires) && a.Status == codexauth.StatusStarting && !a.Finalizing && len(g.digest) == sha256.Size && slices.Equal(g.digest, a.TokenHash)
}
func CodexDispatchAllowed(ctx context.Context, w codexauth.WorkloadRequest) bool {
	g, ok := codexGrant(ctx)
	return ok && g.creating() && w.Provider == g.provider && g.id == w.AttemptID && g.manager == w.ManagerID && g.credential == w.SubjectID && g.scope == w.SubjectType && g.expires.Equal(w.ExpiresAt) && time.Now().Before(g.expires) && validCredentialToken(w.Token, g.digest)
}
func CodexMutationAllowed(ctx context.Context, a *codexauth.Attempt) bool {
	g, ok := codexGrant(ctx)
	return ok && !g.expires.IsZero() && g.matches(a) && slices.Equal(g.digest, a.TokenHash)
}
func CodexTransitionAllowed(ctx context.Context, prev, next *codexauth.Attempt) bool {
	g, ok := codexGrant(ctx)
	if !ok || !CodexMutationAllowed(ctx, prev) || next == nil || prev.ID != next.ID || prev.UserID != next.UserID || prev.ManagerID != next.ManagerID || prev.Scope != next.Scope || prev.CredentialName != next.CredentialName || !prev.ExpiresAt.Equal(next.ExpiresAt) {
		return false
	}
	if prev.Status != codexauth.StatusStarting && prev.Status != codexauth.StatusWaitingForUser {
		return false
	}
	if prev.Finalizing {
		return g.op == workerResult && next.Status == codexauth.StatusAuthorized && !next.Finalizing
	}
	if (g.op == workerChallenge || g.op == workerResult) && !time.Now().Before(prev.ExpiresAt) {
		return false
	}
	switch g.op {
	case entities.PermissionAntigravityInput:
		return prev.InputVersion == g.inputVersion && g.input != "" && time.Now().Before(prev.ExpiresAt) && prev.Status == codexauth.StatusWaitingForUser && next.Status == prev.Status && !next.Finalizing && next.Input == g.input && next.InputVersion == prev.InputVersion+1 && next.Challenge == prev.Challenge && slices.Equal(prev.TokenHash, next.TokenHash)
	case workerChallenge:
		return (prev.Status == codexauth.StatusStarting || g.provider == "antigravity") && prev.Input == next.Input && prev.InputVersion == next.InputVersion && next.Status == codexauth.StatusWaitingForUser && !next.Finalizing && slices.Equal(prev.TokenHash, next.TokenHash)
	case workerResult:
		return (next.Finalizing && prev.Status == next.Status && slices.Equal(prev.TokenHash, next.TokenHash)) || (!next.Finalizing && (next.Status == codexauth.StatusFailed || next.Status == codexauth.StatusDenied))
	case entities.PermissionCodexCancel, entities.PermissionAntigravityCancel:
		return next.Status == codexauth.StatusCancelled && !next.Finalizing
	case entities.PermissionCodexCreate, entities.PermissionAntigravityCreate:
		return next.Status == codexauth.StatusFailed && !next.Finalizing
	case entities.PermissionCodexExchange, entities.PermissionCodexRead, entities.PermissionAntigravityRead:
		return !time.Now().Before(prev.ExpiresAt) && next.Status == codexauth.StatusFailed && !next.Finalizing
	}
	return false
}
func CodexReleaseAllowed(ctx context.Context, a *codexauth.Attempt) bool {
	g, ok := codexGrant(ctx)
	return ok && a != nil && g.id == a.ID && g.owner == a.UserID && g.credential == a.CredentialName && g.manager == a.ManagerID && g.scope == a.Scope && g.expires.Equal(a.ExpiresAt) && !a.Finalizing &&
		(a.Status == codexauth.StatusAuthorized || a.Status == codexauth.StatusDenied || a.Status == codexauth.StatusFailed || a.Status == codexauth.StatusCancelled)
}

// CodexCleanupAllowed binds asynchronous cleanup to the same terminal attempt.
func CodexCleanupAllowed(ctx context.Context, id, manager string) bool {
	g, ok := codexGrant(ctx)
	return ok && (g.op == workerResult || g.op == entities.PermissionCodexCancel || g.op == entities.PermissionAntigravityCancel) && !g.expires.IsZero() && g.id == id && g.manager == manager
}

func (g CodexGrant) creating() bool {
	return g.op == entities.PermissionCodexCreate || g.op == entities.PermissionAntigravityCreate
}
func (g CodexGrant) config() bool {
	return g.op == entities.PermissionCodexConfig || g.op == entities.PermissionAntigravityConfig
}
func AttemptProviderAllowed(ctx context.Context, provider string) bool {
	g, ok := codexGrant(ctx)
	return ok && g.provider == provider
}

func BindAntigravityInput(ctx context.Context, value string) (context.Context, bool) {
	g, ok := codexGrant(ctx)
	if !ok || g.op != entities.PermissionAntigravityInput || g.expires.IsZero() || value == "" || len(value) > 8192 || g.input != "" {
		return ctx, false
	}
	g.input = value
	return context.WithValue(ctx, codexGrantKey{}, g), true
}
