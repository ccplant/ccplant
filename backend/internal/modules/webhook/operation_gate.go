package webhook

import "sync"

// webhookOperationGate orders configuration changes against deliveries for one
// webhook. A delivery holds a shared admission until it has either been ignored
// or launched; an update takes exclusive admission. Consequently, once a pause
// update returns, no delivery admitted under the previous active configuration
// can create a session later.
type webhookOperationGate struct {
	mu    sync.Mutex
	locks map[string]*webhookOperationLock
}

type webhookOperationLock struct {
	mu   sync.RWMutex
	refs int
}

func newWebhookOperationGate() *webhookOperationGate {
	return &webhookOperationGate{locks: make(map[string]*webhookOperationLock)}
}

func (g *webhookOperationGate) acquire(id string) *webhookOperationLock {
	g.mu.Lock()
	defer g.mu.Unlock()
	lock := g.locks[id]
	if lock == nil {
		lock = &webhookOperationLock{}
		g.locks[id] = lock
	}
	lock.refs++
	return lock
}

func (g *webhookOperationGate) release(id string, lock *webhookOperationLock) {
	g.mu.Lock()
	defer g.mu.Unlock()
	lock.refs--
	if lock.refs == 0 && g.locks[id] == lock {
		delete(g.locks, id)
	}
}

func (g *webhookOperationGate) delivery(id string, operation func() error) error {
	lock := g.acquire(id)
	lock.mu.RLock()
	defer func() {
		lock.mu.RUnlock()
		g.release(id, lock)
	}()
	return operation()
}

func (g *webhookOperationGate) update(id string, operation func() error) error {
	lock := g.acquire(id)
	lock.mu.Lock()
	defer func() {
		lock.mu.Unlock()
		g.release(id, lock)
	}()
	return operation()
}
