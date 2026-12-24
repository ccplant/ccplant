package app

import (
	"context"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

const sandboxDomainCollectionConcurrency = 8

// SandboxDomainCollector periodically reads execution-plane domain logs and
// merges policy-owned observations into the application datastore.
type SandboxDomainCollector struct {
	sessionManager portrepos.SessionManager
	domainReader   portrepos.SessionSandboxDomainReader
	domainRepo     portrepos.SandboxDomainRepository
	interval       time.Duration
}

func newSandboxDomainCollector(
	sessionManager portrepos.SessionManager,
	domainReader portrepos.SessionSandboxDomainReader,
	domainRepo portrepos.SandboxDomainRepository,
	interval time.Duration,
) *SandboxDomainCollector {
	return &SandboxDomainCollector{sessionManager: sessionManager, domainReader: domainReader, domainRepo: domainRepo, interval: interval}
}

func (c *SandboxDomainCollector) start(ctx context.Context) {
	log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Starting (interval: %s)", c.interval)
	c.collect(ctx)

	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Stopped")
			return
		case <-ticker.C:
			c.collect(ctx)
		}
	}
}

type sandboxDomainCollectionResult struct {
	policyID string
	session  string
	domains  *portrepos.SandboxDomains
	err      error
}

func (c *SandboxDomainCollector) collect(ctx context.Context) {
	startedAt := time.Now()
	sessions, err := c.listSessions(ctx)
	if err != nil {
		log.Printf("[SANDBOX_DOMAIN_COLLECTOR] List sessions failed: %v", err)
		return
	}

	results := make(chan sandboxDomainCollectionResult)
	semaphore := make(chan struct{}, sandboxDomainCollectionConcurrency)
	var workers sync.WaitGroup
	eligible := 0
	for _, session := range sessions {
		policyID := sandboxPolicyID(session)
		if policyID == "" {
			continue
		}
		eligible++
		workers.Add(1)
		go func(session entities.Session, policyID string) {
			defer workers.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				return
			}
			readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			domains, readErr := c.domainReader.GetSessionSandboxDomains(readCtx, session.ID())
			select {
			case results <- sandboxDomainCollectionResult{policyID: policyID, session: session.ID(), domains: domains, err: readErr}:
			case <-ctx.Done():
			}
		}(session, policyID)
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
	succeeded := 0
	failed := 0
	for result := range results {
		if result.err != nil || result.domains == nil {
			failed++
			log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Read failed session=%s: %v", result.session, result.err)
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
		allowed := sortedDomainSet(sets.allowed)
		denied := sortedDomainSet(sets.denied)
		if _, err := c.domainRepo.MergeObserved(ctx, policyID, allowed, denied, time.Now()); err != nil {
			log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Merge failed policy=%s: %v", policyID, err)
			continue
		}
		updated++
	}
	log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Completed sessions_seen=%d eligible=%d succeeded=%d failed=%d policies_updated=%d duration_ms=%d", len(sessions), eligible, succeeded, failed, updated, time.Since(startedAt).Milliseconds())
}

func (c *SandboxDomainCollector) listSessions(ctx context.Context) ([]entities.Session, error) {
	if lister, ok := c.sessionManager.(portrepos.SessionContextLister); ok {
		return lister.ListSessionsContext(ctx, entities.SessionFilter{})
	}
	return c.sessionManager.ListSessions(entities.SessionFilter{}), nil
}

func sandboxPolicyID(session entities.Session) string {
	if provider, ok := session.(portrepos.SessionSandboxRuntimeProvider); ok {
		if sandbox, known := provider.SandboxRuntime(); known {
			return sandbox.PolicyID
		}
	}
	if provider, ok := session.(interface{ SandboxPolicyID() string }); ok {
		return provider.SandboxPolicyID()
	}
	return ""
}

func sortedDomainSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
