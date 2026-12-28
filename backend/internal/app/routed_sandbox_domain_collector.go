package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"

	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type sandboxDomainControlTunnel interface {
	IsConnected(context.Context, string) bool
	Do(context.Context, string, string, string, *http.Request) (*http.Response, error)
}

// routedSandboxDomainCollector collects observations owned by external
// Session Managers. Routes are the API's durable inventory and carry the
// immutable policy identity resolved when the session was allocated.
type routedSandboxDomainCollector struct {
	routes   portrepos.SessionRouteRepository
	tunnel   sandboxDomainControlTunnel
	domains  portrepos.SandboxDomainRepository
	interval time.Duration
}

func newRoutedSandboxDomainCollector(routes portrepos.SessionRouteRepository, tunnel sandboxDomainControlTunnel, domains portrepos.SandboxDomainRepository, interval time.Duration) *routedSandboxDomainCollector {
	return &routedSandboxDomainCollector{routes: routes, tunnel: tunnel, domains: domains, interval: interval}
}

func (c *routedSandboxDomainCollector) start(ctx context.Context) {
	log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Starting (interval: %s)", c.interval)
	c.collect(ctx)
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Stopped")
			return
		case <-ticker.C:
			c.collect(ctx)
		}
	}
}

func (c *routedSandboxDomainCollector) collect(ctx context.Context) {
	routes, err := c.routes.List(ctx, "")
	if err != nil {
		log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] List routes failed: %v", err)
		return
	}
	sources := make([]sandboxDomainCollectionSource, 0, len(routes))
	for _, route := range routes {
		source := routedSandboxDomainSource(route)
		if source.PolicyID == "" {
			continue
		}
		sources = append(sources, sandboxDomainCollectionSource{
			initial: source,
			current: func(ctx context.Context) auth.SandboxDomainSource {
				current, err := c.routes.Get(ctx, route.SessionID)
				if err != nil {
					log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Route recheck failed session=%s: %v", route.SessionID, err)
					return auth.SandboxDomainSource{}
				}
				return routedSandboxDomainSource(current)
			},
			read: func(ctx context.Context) (*portrepos.SandboxDomains, error) {
				return c.read(ctx, route)
			},
		})
	}
	collectSandboxDomainSources(ctx, c.domains, sources)
}

func routedSandboxDomainSource(route *portrepos.SessionRoute) auth.SandboxDomainSource {
	if route == nil || route.Transport != portrepos.SessionRouteTransportDirectRuntime || route.Generation <= 0 || route.Sandbox == nil || !route.Sandbox.Enabled || route.ManagerID == "" || route.RemoteSessionID == "" {
		return auth.SandboxDomainSource{}
	}
	return auth.SandboxDomainSource{
		Runtime: auth.SandboxDomainTarget{
			ID: route.SessionID, Owner: route.UserID, Scope: route.Scope, Team: route.TeamID,
			Runtime: route.ManagerID + "/" + route.RemoteSessionID, CreatedAt: route.StartedAt, RuntimeGeneration: route.Generation,
		},
		PolicyID: route.Sandbox.PolicyID, PolicyVersion: route.Sandbox.PolicyVersion,
	}
}

func (c *routedSandboxDomainCollector) read(ctx context.Context, route *portrepos.SessionRoute) (*portrepos.SandboxDomains, error) {
	if !auth.SandboxDomainRuntimeMatches(ctx, routedSandboxDomainSource(route).Runtime) || !c.tunnel.IsConnected(ctx, route.SessionID) {
		return nil, fmt.Errorf("runtime is not connected")
	}
	req, err := esmcontrol.NewSandboxDomainsRequest(ctx, route.SessionID, route.RemoteSessionID, route.Generation)
	if err != nil {
		return nil, err
	}
	resp, err := c.tunnel.Do(ctx, route.SessionID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("runtime returned HTTP %d", resp.StatusCode)
	}
	var domains portrepos.SandboxDomains
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&domains); err != nil {
		return nil, err
	}
	return &domains, nil
}
