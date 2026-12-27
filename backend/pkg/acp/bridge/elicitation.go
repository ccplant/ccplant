package bridge

import (
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

type elicitationView struct {
	acp.ElicitationParams
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expiresAt"`
	Status    string    `json:"status"`
}

type pendingElicitation struct {
	view    elicitationView
	request acp.ElicitationRequest
	timer   *time.Timer
}

func (b *Bridge) addElicitation(req acp.ElicitationRequest) {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	if req.Context.Err() != nil {
		return
	}
	cancel := func() { req.Reply <- acp.ElicitationResult{Action: "cancel"} }
	if (req.Params.SessionID != b.sessionId && (b.acp == nil || !b.acp.CanInteractWithSession(req.Params.SessionID))) || len(b.elicitations) >= 8 {
		cancel()
		return
	}
	for _, pending := range b.elicitations {
		if req.Params.Mode == "url" && pending.view.ElicitationID == req.Params.ElicitationID && pending.view.Status != "completed" {
			cancel()
			return
		}
	}
	id := uuid.NewString()
	pending := &pendingElicitation{
		view:    elicitationView{ElicitationParams: req.Params, ID: id, ExpiresAt: req.Deadline, Status: "pending"},
		request: req,
	}
	pending.timer = time.AfterFunc(time.Until(req.Deadline), func() {
		b.subsMu.Lock()
		defer b.subsMu.Unlock()
		if _, exists := b.elicitations[id]; exists {
			delete(b.elicitations, id)
			b.publishElicitationsLocked()
		}
	})
	b.elicitations[id] = pending
	b.publishElicitationsLocked()
}

func (b *Bridge) replyElicitation(id string, result acp.ElicitationResult) bool {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	pending, ok := b.elicitations[id]
	if !ok || !time.Now().Before(pending.view.ExpiresAt) {
		return false
	}
	if pending.view.Status != "pending" {
		if result.Action != "cancel" || result.Content != nil {
			return false
		}
	} else {
		if pending.request.Context.Err() != nil || !pending.request.Validate(result) {
			return false
		}
		pending.request.Reply <- result
		if result.Action == "accept" && pending.view.Mode == "url" {
			pending.view.Status = "waiting"
			b.publishElicitationsLocked()
			return true
		}
	}
	pending.timer.Stop()
	delete(b.elicitations, id)
	b.publishElicitationsLocked()
	return true
}

func (b *Bridge) completeElicitation(agentID string) {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	for _, pending := range b.elicitations {
		if pending.view.ElicitationID == agentID && pending.view.Status == "waiting" {
			pending.view.Status = "completed"
			pending.view.URL = ""
			b.publishElicitationsLocked()
			return
		}
	}
}

func (b *Bridge) cancelElicitations() { b.cancelElicitationsFor("") }

func (b *Bridge) cancelElicitationsFor(sessionID string) {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	for id, pending := range b.elicitations {
		if sessionID != "" && pending.view.SessionID != sessionID {
			continue
		}
		if pending.view.Status == "pending" {
			pending.request.Reply <- acp.ElicitationResult{Action: "cancel"}
		}
		pending.timer.Stop()
		delete(b.elicitations, id)
	}
	b.publishElicitationsLocked()
}

func (b *Bridge) elicitationViewsLocked() []elicitationView {
	views := make([]elicitationView, 0, len(b.elicitations))
	for _, pending := range b.elicitations {
		views = append(views, pending.view)
	}
	slices.SortFunc(views, func(a, b elicitationView) int {
		if order := a.ExpiresAt.Compare(b.ExpiresAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return views
}

func (b *Bridge) publishElicitationsLocked() {
	views := b.elicitationViewsLocked()
	for _, sub := range b.subs {
		// Snapshots supersede earlier queued states for a slow browser.
		select {
		case <-sub.elicitations:
		default:
		}
		sub.elicitations <- views
	}
}
