package esmcontrol

import (
	"context"
	"net/http"
)

// A forwarded session HTTP path or header cannot select a provisioner operation.
const SandboxDomainsPath = "/internal/sandbox-domains"

type sandboxKey struct{}
type sandboxTarget struct {
	session, runner string
	generation      int64
}

// NewSandboxDomainsRequest is used after the API or collector checks its grant.
func NewSandboxDomainsRequest(ctx context.Context, session, runner string, generation int64) (*http.Request, error) {
	target := sandboxTarget{session, runner, generation}
	return http.NewRequestWithContext(context.WithValue(ctx, sandboxKey{}, target), http.MethodGet, "http://session.local"+SandboxDomainsPath, nil)
}

func (c *Command) BindSandboxDomains(req *http.Request) bool {
	target, ok := req.Context().Value(sandboxKey{}).(sandboxTarget)
	if !ok || target.session == "" || target.runner == "" || target.generation <= 0 || c.ManagerID != target.session || c.SessionID != target.session || c.RemoteSessionID != target.runner ||
		c.Method != http.MethodGet || c.Path != SandboxDomainsPath || c.RawQuery != "" || len(c.Body) != 0 {
		return false
	}
	c.SandboxGeneration = target.generation
	c.Headers = nil
	return true
}
