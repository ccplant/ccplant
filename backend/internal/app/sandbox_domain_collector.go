package app

import (
	"context"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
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

type sandboxDomainCollectionSource struct {
	initial auth.SandboxDomainSource
	current func(context.Context) auth.SandboxDomainSource
	read    func(context.Context) (*portrepos.SandboxDomains, error)
}

type sandboxDomainCollectionResult struct {
	source  sandboxDomainCollectionSource
	grant   auth.SandboxDomainCollectGrant
	domains *portrepos.SandboxDomains
}

func (c *SandboxDomainCollector) collect(ctx context.Context) {
	sessions, err := c.listSessions(ctx)
	if err != nil {
		log.Printf("[SANDBOX_DOMAIN_COLLECTOR] List sessions failed: %v", err)
		return
	}
	sources := make([]sandboxDomainCollectionSource, 0, len(sessions))
	for _, session := range sessions {
		if session == nil {
			continue
		}
		source := localSandboxDomainSource(session)
		if source.PolicyID == "" {
			continue
		}
		sources = append(sources, sandboxDomainCollectionSource{
			initial: source,
			current: func(context.Context) auth.SandboxDomainSource {
				return localSandboxDomainSource(c.sessionManager.GetSession(session.ID()))
			},
			read: func(ctx context.Context) (*portrepos.SandboxDomains, error) {
				return c.domainReader.GetSessionSandboxDomains(auth.WithSandboxDomainRuntimeRead(ctx, session.ID()), session.ID())
			},
		})
	}
	collectSandboxDomainSources(ctx, c.domainRepo, sources)
}

func collectSandboxDomainSources(ctx context.Context, repo portrepos.SandboxDomainRepository, sources []sandboxDomainCollectionSource) {
	ctx = auth.WithSandboxDomainCollection(ctx)
	results := make(chan sandboxDomainCollectionResult, len(sources))
	semaphore := make(chan struct{}, sandboxDomainCollectionConcurrency)
	var workers sync.WaitGroup
	for _, source := range sources {
		select {
		case semaphore <- struct{}{}:
		case <-ctx.Done():
			workers.Wait()
			return
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-semaphore }()
			readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			grant, err := repo.AuthorizeCollection(readCtx, source.initial)
			if err != nil {
				log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Cannot authorize collection for session=%s: %v", source.initial.Runtime.ID, err)
				return
			}
			if source.current(readCtx) != source.initial {
				return
			}
			domains, err := source.read(readCtx)
			if err != nil {
				log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Read failed session=%s: %v", source.initial.Runtime.ID, err)
				return
			}
			if domains != nil {
				results <- sandboxDomainCollectionResult{source: source, grant: grant, domains: domains}
			}
		}()
	}
	workers.Wait()
	close(results)

	type batch struct {
		allowed, denied map[string]struct{}
		grants          []auth.SandboxDomainMergeGrant
	}
	policies := make(map[string]*batch)
	for result := range results {
		merge, ok := result.grant.Complete(ctx, result.source.current)
		if !ok {
			continue
		}
		id := result.source.initial.PolicyID
		group := policies[id]
		if group == nil {
			group = &batch{allowed: make(map[string]struct{}), denied: make(map[string]struct{})}
			policies[id] = group
		}
		group.grants = append(group.grants, merge)
		for _, domain := range result.domains.Allowed {
			group.allowed[domain] = struct{}{}
		}
		for _, domain := range result.domains.Denied {
			group.denied[domain] = struct{}{}
		}
	}
	for id, group := range policies {
		if _, err := repo.MergeObserved(ctx, id, sortedDomainSet(group.allowed), sortedDomainSet(group.denied), time.Now(), group.grants); err != nil {
			log.Printf("[SANDBOX_DOMAIN_COLLECTOR] Merge failed policy=%s: %v", id, err)
		}
	}
}

func localSandboxDomainSource(session entities.Session) auth.SandboxDomainSource {
	if session == nil {
		return auth.SandboxDomainSource{}
	}
	source := auth.SandboxDomainSource{Runtime: auth.SandboxDomainTarget{
		ID: session.ID(), Owner: session.UserID(), Scope: string(session.Scope()), Team: session.TeamID(), CreatedAt: session.StartedAt(),
	}}
	if provider, ok := session.(portrepos.SessionSandboxRuntimeProvider); ok {
		if sandbox, known := provider.SandboxRuntime(); known {
			if sandbox.Enabled {
				source.PolicyID, source.PolicyVersion = sandbox.PolicyID, sandbox.PolicyVersion
			}
			return source
		}
	}
	if provider, ok := session.(interface{ SandboxPolicyID() string }); ok {
		source.PolicyID = provider.SandboxPolicyID()
	}
	return source
}

func (c *SandboxDomainCollector) listSessions(ctx context.Context) ([]entities.Session, error) {
	if lister, ok := c.sessionManager.(portrepos.SessionContextLister); ok {
		return lister.ListSessionsContext(ctx, entities.SessionFilter{})
	}
	return c.sessionManager.ListSessions(entities.SessionFilter{}), nil
}

func sortedDomainSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
