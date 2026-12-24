package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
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
	startedAt := time.Now()
	routes, err := c.routes.List(ctx, "")
	if err != nil {
		log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] List routes failed: %v", err)
		return
	}
	results := make(chan sandboxDomainCollectionResult)
	semaphore := make(chan struct{}, sandboxDomainCollectionConcurrency)
	var workers sync.WaitGroup
	eligible := 0
	for _, route := range routes {
		if route == nil || route.Sandbox == nil || !route.Sandbox.Enabled || route.Sandbox.PolicyID == "" || route.ManagerID == "" || route.RemoteSessionID == "" {
			continue
		}
		eligible++
		workers.Add(1)
		go func(route *portrepos.SessionRoute) {
			defer workers.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				return
			}
			readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			domains, readErr := c.read(readCtx, route)
			select {
			case results <- sandboxDomainCollectionResult{policyID: route.Sandbox.PolicyID, session: route.SessionID, domains: domains, err: readErr}:
			case <-ctx.Done():
			}
		}(route)
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	type domainSets struct {
		allowed map[string]struct{}
		denied  map[string]struct{}
	}
	policyData := make(map[string]*domainSets)
	succeeded, failed := 0, 0
	for result := range results {
		if result.err != nil || result.domains == nil {
			failed++
			log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Read failed session=%s: %v", result.session, result.err)
			continue
		}
		succeeded++
		sets := policyData[result.policyID]
		if sets == nil {
			sets = &domainSets{allowed: make(map[string]struct{}), denied: make(map[string]struct{})}
			policyData[result.policyID] = sets
		}
		for _, domain := range result.domains.Allowed {
			sets.allowed[domain] = struct{}{}
		}
		for _, domain := range result.domains.Denied {
			sets.denied[domain] = struct{}{}
		}
	}
	updated := 0
	for policyID, sets := range policyData {
		allowed, denied := domainSetValues(sets.allowed), domainSetValues(sets.denied)
		if _, err := c.domains.MergeObserved(ctx, policyID, allowed, denied, time.Now()); err != nil {
			log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Merge failed policy=%s: %v", policyID, err)
			continue
		}
		updated++
	}
	log.Printf("[ROUTED_SANDBOX_DOMAIN_COLLECTOR] Completed routes_seen=%d eligible=%d succeeded=%d failed=%d policies_updated=%d duration_ms=%d", len(routes), eligible, succeeded, failed, updated, time.Since(startedAt).Milliseconds())
}

func (c *routedSandboxDomainCollector) read(ctx context.Context, route *portrepos.SessionRoute) (*portrepos.SandboxDomains, error) {
	if !c.tunnel.IsConnected(ctx, route.ManagerID) {
		return nil, fmt.Errorf("manager is not connected")
	}
	target := "http://esm.local/api/v1/sessions/" + url.PathEscape(route.RemoteSessionID) + "/sandbox-domains"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.tunnel.Do(ctx, route.ManagerID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("manager returned HTTP %d", resp.StatusCode)
	}
	var domains portrepos.SandboxDomains
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&domains); err != nil {
		return nil, err
	}
	return &domains, nil
}

func domainSetValues(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
