package runtimeconfig

import (
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/settingspatch"
)

type service uint8
type operation uint8

const (
	apiService service = iota + 1
	managerService
	notificationService
)
const (
	readBase operation = iota + 1
	readDefaults
	readURL
)

// These identities are wired at startup, never decoded from HTTP or jobs.
type runtimeReader struct {
	provider *Provider
	service  service
}

// A non-zero sized identity distinguishes invocations of context-free hooks.
type runtimeCall struct{ _ byte }
type runtimeGrant struct {
	reader runtimeReader
	call   *runtimeCall
	op     operation
	scope  authzscope.ScopeID
}

func (r runtimeReader) issue(call *runtimeCall, op operation) runtimeGrant {
	allowed := r.service == apiService && op == readBase ||
		r.service == managerService && (op == readBase || op == readDefaults) ||
		r.service == notificationService && op == readURL
	if !allowed || r.provider == nil || call == nil {
		return runtimeGrant{}
	}
	return runtimeGrant{r, call, op, authzscope.SystemScope()}
}

func (g runtimeGrant) matches(p *Provider, call *runtimeCall, op operation) bool {
	return p != nil && p == g.reader.provider && call != nil && g.call == call && g.op == op && authzscope.Allows(g.scope, authzscope.SystemScope()) && g == g.reader.issue(call, op)
}

func (r runtimeReader) Current() *config.Config {
	call := new(runtimeCall)
	return r.provider.currentConfig(call, r.issue(call, readBase))
}

func (p *Provider) currentConfig(call *runtimeCall, g runtimeGrant) *config.Config {
	if !g.matches(p, call, readBase) {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneConfig(p.current)
}

func (r runtimeReader) AgentDefaults() settingspatch.SettingsPatch {
	call := new(runtimeCall)
	return r.provider.agentDefaults(call, r.issue(call, readDefaults))
}
