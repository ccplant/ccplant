// Package settingsaccess gives trusted consumers one read of their selected
// settings layer. These contexts never authorize saving or deleting settings.
package settingsaccess

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type key struct{}
type purpose uint8

const (
	launch purpose = iota + 1
	baseLayer
	slack
	profile
	secret
	managerIndex
	challengeIndex
	homeIndex
	notification
)

type read struct {
	worker  serviceauth.Principal
	purpose purpose
	owner   string
}

func bind(ctx context.Context, p purpose, name string) context.Context {
	g := read{purpose: p, owner: name}
	if worker, ok := serviceauth.FromContext(ctx); ok {
		g.worker = worker
	}
	return context.WithValue(ctx, key{}, g)
}
func Base(ctx context.Context) context.Context                { return bind(ctx, baseLayer, "base") }
func Launch(ctx context.Context, name string) context.Context { return bind(ctx, launch, name) }
func Notification(ctx context.Context, name string) context.Context {
	return bind(ctx, notification, name)
}
func Slack(ctx context.Context, name string) context.Context   { return bind(ctx, slack, name) }
func Profile(ctx context.Context, name string) context.Context { return bind(ctx, profile, name) }
func Secret(ctx context.Context, name string) context.Context  { return bind(ctx, secret, name) }
func ManagerIndex(ctx context.Context) context.Context         { return bind(ctx, managerIndex, "") }
func ChallengeIndex(ctx context.Context) context.Context       { return bind(ctx, challengeIndex, "") }

// A worker cannot carry a read across requests or borrow an interactive grant.
func (r read) matches(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if r.worker.Kind() == 0 {
		_, worker := serviceauth.FromContext(ctx)
		return !worker
	}
	if !r.worker.Matches(ctx) {
		return false
	}
	if _, mixed := auth.AuthenticatedPrincipalFromContext(ctx); mixed {
		return false
	}
	switch r.worker.Kind() {
	case serviceauth.SlackWorker:
		return r.purpose == slack || r.purpose == homeIndex || r.purpose == challengeIndex || r.purpose == launch || r.purpose == profile || r.purpose == baseLayer
	case serviceauth.Worker:
		return r.purpose == launch || r.purpose == profile || r.purpose == baseLayer
	}
	return false
}
func List(ctx context.Context) bool {
	r, _ := ctx.Value(key{}).(read)
	return r.matches(ctx) && (r.purpose == managerIndex || r.purpose == challengeIndex || r.purpose == homeIndex)
}
func Allows(ctx context.Context, name string) bool {
	r, _ := ctx.Value(key{}).(read)
	scope := auth.SettingsScope(name)
	if !r.matches(ctx) || scope == (authzscope.ScopeID{}) {
		return false
	}
	if List(ctx) {
		return r.purpose == managerIndex || authzscope.Allows(scope, authzscope.UserScope(name))
	}
	if r.owner != name {
		return false
	}
	switch r.purpose {
	case baseLayer:
		return authzscope.Allows(scope, authzscope.SystemScope())
	case secret:
		return true
	case notification:
		return authzscope.Allows(scope, authzscope.UserScope(name))
	case launch, slack, profile:
		return !authzscope.Allows(scope, authzscope.SystemScope())
	}
	return false
}

const ScopeAnnotation = "agentapi.proxy/settings-scope"

func Scope(name string) string {
	s := auth.SettingsScope(name)
	switch {
	case authzscope.Allows(s, authzscope.SystemScope()):
		return "system"
	case authzscope.Allows(s, authzscope.TeamScope(name)):
		return "team"
	case authzscope.Allows(s, authzscope.UserScope(name)):
		return "user"
	}
	return ""
}

// StoredName never reconstructs a slash from a lossy Kubernetes label.
func StoredName(name, label string, annotations map[string]string) string {
	if name == "" {
		name = label
	}
	scope := Scope(name)
	if v, ok := annotations[ScopeAnnotation]; ok && v != scope {
		return ""
	}
	if scope == "" {
		return ""
	}
	return name
}

func HomeIndex(ctx context.Context) context.Context { return bind(ctx, homeIndex, "") }

// ProjectIndex limits a cross-owner search to fields needed by that consumer.
func ProjectIndex(ctx context.Context, s *entities.Settings) *entities.Settings {
	r, _ := ctx.Value(key{}).(read)
	out := entities.NewSettings(s.Name())
	switch r.purpose {
	case managerIndex:
		out.SetExternalSessionManagers(s.ExternalSessionManagers())
	case homeIndex:
		out.SetSlackHomeChannelEnabled(s.SlackHomeChannelEnabled())
		out.SetSlackIdentity(s.SlackIdentity())
	case challengeIndex:
		out.SetSlackChallenge(s.SlackChallenge())
	}
	return out
}
