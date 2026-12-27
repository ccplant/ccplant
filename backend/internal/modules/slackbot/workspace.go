package slackbot

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// Only runOnce creates this identity, after auth.test on the bot credential.
// Reconnection cancels the old context, including its in-flight cache grants.
type socketIdentity struct {
	workspace, bot, user string
	credential           [32]byte
	scope                authzscope.ScopeID
	done                 <-chan struct{}
}
type socketKey struct{}
type eventKey struct{}
type socketEvent struct {
	socket  *socketIdentity
	channel string
}

func socketContext(ctx context.Context, workspace, bot, user, token string) context.Context {
	if !auth.ValidSlackIdentifier(workspace) || bot == "" || user == "" || token == "" {
		return ctx
	}
	return context.WithValue(ctx, socketKey{}, &socketIdentity{workspace, bot, user, sha256.Sum256([]byte(token)), authzscope.SystemScope(), ctx.Done()})
}
func socketEventContext(ctx context.Context, bot, workspace, channel string) (context.Context, bool) {
	actor, ok := ctx.Value(socketKey{}).(*socketIdentity)
	if !ok || ctx.Err() != nil || actor.bot != bot || actor.workspace != workspace || !auth.ValidSlackIdentifier(channel) {
		return ctx, false
	}
	select {
	case <-actor.done:
		return ctx, false
	default:
	}
	return context.WithValue(ctx, eventKey{}, &socketEvent{actor, channel}), true
}

type channelRead struct{}
type channelWrite struct{}
type channelGrant[Op channelRead | channelWrite] struct {
	event          *socketEvent
	resolver       *SlackChannelResolver
	namespace, key string
}

func channelPermit[Op channelRead | channelWrite](ctx context.Context, r *SlackChannelResolver, channel, token string) (channelGrant[Op], bool) {
	var zero channelGrant[Op]
	event, ok := ctx.Value(eventKey{}).(*socketEvent)
	if !ok || ctx.Err() != nil || event.channel != channel || r == nil || r.namespace == "" || event.socket.credential != sha256.Sum256([]byte(token)) {
		return zero, false
	}
	a := event.socket
	// Old unscoped channel keys provide no ownership evidence.
	digest := sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%q:%x", a.workspace, a.bot, a.user, a.credential)))
	g := channelGrant[Op]{event, r, r.namespace, fmt.Sprintf("v2.%x.%s", digest, channel)}
	return g, g.matches(ctx, r)
}
func (g channelGrant[Op]) matches(ctx context.Context, r *SlackChannelResolver) bool {
	if ctx.Err() != nil || r == nil || r != g.resolver || r.namespace != g.namespace || g.event == nil || ctx.Value(eventKey{}) != g.event || ctx.Value(socketKey{}) != g.event.socket {
		return false
	}
	select {
	case <-g.event.socket.done:
		return false
	default:
	}
	return authzscope.Allows(g.event.socket.scope, authzscope.SystemScope())
}
