package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
)

type sandboxDomainRuntimeReadKey struct{}

// SandboxDomainRuntimeReadGrant is valid only for the selected runtime in the
// authenticated request or collection that produced it.
type SandboxDomainRuntimeReadGrant struct {
	target     SandboxDomainTarget
	request    *authenticatedIdentity
	collection *sandboxDomainCollection
	transport  *http.Request
}

func SandboxDomainSessionTarget(session entities.Session) SandboxDomainTarget {
	if session == nil {
		return SandboxDomainTarget{}
	}
	return SandboxDomainTarget{ID: session.ID(), Owner: session.UserID(), Scope: string(session.Scope()), Team: session.TeamID(), CreatedAt: session.StartedAt().UTC()}
}

func (g SessionSandboxDomainsReadGrant) RuntimeRead(ctx context.Context, target SandboxDomainTarget) (context.Context, bool) {
	if !g.Matches(ctx, target) {
		return ctx, false
	}
	return context.WithValue(ctx, sandboxDomainRuntimeReadKey{}, SandboxDomainRuntimeReadGrant{target: target, request: g.request}), true
}

func (g SandboxDomainCollectGrant) RuntimeRead(ctx context.Context, current SandboxDomainSource) (context.Context, bool) {
	collection, ok := sandboxCollection(ctx)
	if !ok || ctx.Err() != nil || collection != g.collection || current != g.source {
		return ctx, false
	}
	return context.WithValue(ctx, sandboxDomainRuntimeReadKey{}, SandboxDomainRuntimeReadGrant{target: current.Runtime, collection: collection}), true
}

func sandboxDomainTransport(req *http.Request, session entities.Session, prefix string) (context.Context, bool) {
	ctx := req.Context()
	target := SandboxDomainSessionTarget(session)
	if ctx.Err() != nil || req.Method != http.MethodGet || target.ID == "" || req.URL.Path != prefix+target.ID+"/sandbox-domains" {
		return ctx, false
	}
	return context.WithValue(ctx, sandboxDomainRuntimeReadKey{}, SandboxDomainRuntimeReadGrant{target: target, transport: req}), true
}

// These two entry points use the private listener or ESM credentials. Neither
// can turn a public principal or an arbitrary runtime ID into read authority.
func SandboxDomainManagerRead(req *http.Request, session entities.Session, expected [sha256.Size]byte) (context.Context, bool) {
	token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	hash := sha256.Sum256([]byte(token))
	if !ok || token == "" || subtle.ConstantTimeCompare(hash[:], expected[:]) != 1 {
		return req.Context(), false
	}
	return sandboxDomainTransport(req, session, "/internal/session-manager/v1/sessions/")
}

func SandboxDomainESMRead(req *http.Request, session entities.Session, secret []byte) (context.Context, bool) {
	timestamp := req.Header.Get(hmacutil.TimestampHeader)
	message := hmacutil.BuildMessage(req.Method, req.URL.RequestURI(), timestamp, nil)
	if len(secret) == 0 || hmacutil.ValidateTimestamp(timestamp) != nil || !hmacutil.Verify(secret, message, req.Header.Get("X-Hub-Signature-256")) {
		return req.Context(), false
	}
	return sandboxDomainTransport(req, session, "/api/v1/sessions/")
}

func SandboxDomainRuntimeReadAuthorized(ctx context.Context, id string) bool {
	grant, ok := ctx.Value(sandboxDomainRuntimeReadKey{}).(SandboxDomainRuntimeReadGrant)
	if !ok || ctx.Err() != nil || id == "" || grant.target.ID != id {
		return false
	}
	if actor, authenticated := AuthenticatedPrincipalFromContext(ctx); authenticated {
		return grant.request == actor.snapshot
	}
	if grant.collection != nil {
		return ctx.Value(sandboxDomainCollectionKey{}) == grant.collection
	}
	return grant.transport != nil && grant.transport.Context().Err() == nil
}

func SandboxDomainRuntimeMatches(ctx context.Context, target SandboxDomainTarget) bool {
	grant, ok := ctx.Value(sandboxDomainRuntimeReadKey{}).(SandboxDomainRuntimeReadGrant)
	return ok && grant.target == target && SandboxDomainRuntimeReadAuthorized(ctx, target.ID)
}
