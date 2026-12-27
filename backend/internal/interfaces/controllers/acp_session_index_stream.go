package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type acpIndexSubscription struct {
	scope    acpIndexScope
	initial  []acpIndexRow
	deadline time.Time
	attached bool
	done     chan struct{}
}

type acpIndexSubscriptions struct {
	mu     sync.Mutex
	active map[string]*acpIndexSubscription
}

func (s *acpIndexSubscriptions) removeLocked(id string) {
	if sub := s.active[id]; sub != nil {
		close(sub.done)
		delete(s.active, id)
	}
}

func (c *ACPController) handleIndexSubscription(ctx echo.Context, req acpRequest) error {
	var params struct {
		Cwd string `json:"cwd"`
		ID  string `json:"subscriptionId"`
	}
	if json.Unmarshal(req.Params, &params) != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "invalid subscription params"))
	}
	a := auth.GetAuthorizationContext(ctx)
	if a == nil || a.PersonalScope.UserID == "" {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "permission denied"))
	}
	store := &c.indexSubscriptions
	if req.Method == "_session/list/unsubscribe" {
		if params.ID == "" {
			return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "subscriptionId is required"))
		}
		store.mu.Lock()
		if sub := store.active[params.ID]; sub != nil && sub.scope == newACPIndexScope(a, sub.scope.Cwd, "all") {
			store.removeLocked(params.ID)
		}
		store.mu.Unlock()
		return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, struct{}{}))
	}
	if !path.IsAbs(params.Cwd) {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32602, "cwd must be an absolute path"))
	}
	scope := newACPIndexScope(a, path.Clean(params.Cwd), "all")
	rows, err := c.acpIndexInventory(ctx.Request().Context(), a, scope)
	if err != nil {
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index unavailable"))
	}
	id := uuid.NewString()
	now := time.Now()
	store.mu.Lock()
	for id, sub := range store.active {
		if !sub.attached && now.After(sub.deadline) {
			store.removeLocked(id)
		}
	}
	if len(store.active) >= 128 {
		store.mu.Unlock()
		return ctx.JSON(http.StatusOK, acpErrResp(req.ID, -32603, "session index subscriptions are full"))
	}
	if store.active == nil {
		store.active = make(map[string]*acpIndexSubscription)
	}
	store.active[id] = &acpIndexSubscription{scope: scope, initial: rows, deadline: now.Add(time.Minute), done: make(chan struct{})}
	store.mu.Unlock()
	return ctx.JSON(http.StatusOK, acpSuccessResp(req.ID, map[string]string{"subscriptionId": id}))
}

func (c *ACPController) streamIndexSubscription(ctx echo.Context, id string) error {
	a := auth.GetAuthorizationContext(ctx)
	store := &c.indexSubscriptions
	store.mu.Lock()
	sub := store.active[id]
	if sub == nil || sub.attached || time.Now().After(sub.deadline) ||
		a == nil || sub.scope != newACPIndexScope(a, sub.scope.Cwd, "all") {
		store.mu.Unlock()
		return echo.NewHTTPError(http.StatusNotFound, "subscription not found")
	}
	sub.attached = true
	store.mu.Unlock()
	defer func() {
		store.mu.Lock()
		store.removeLocked(id)
		store.mu.Unlock()
	}()

	w := ctx.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	w.Flush()

	previous := make(map[string]acpIndexRow, len(sub.initial))
	for _, row := range sub.initial {
		previous[row.ID] = row
	}
	sub.initial = nil
	rctx := ctx.Request().Context()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-rctx.Done():
			return nil
		case <-sub.done:
			return nil
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return nil
			}
			w.Flush()
		case <-ticker.C:
			rows, err := c.acpIndexInventory(rctx, a, sub.scope)
			if err != nil {
				continue
			}
			current := make(map[string]acpIndexRow, len(rows))
			changed := make([]acpIndexRow, 0)
			removed := make([]string, 0)
			for _, row := range rows {
				current[row.ID] = row
				if !reflect.DeepEqual(previous[row.ID], row) {
					changed = append(changed, row)
				}
			}
			for id := range previous {
				if _, exists := current[id]; !exists {
					removed = append(removed, id)
				}
			}
			previous = current
			if len(changed) == 0 && len(removed) == 0 {
				continue
			}
			slices.SortFunc(changed, func(a, b acpIndexRow) int {
				return compareACPIndexPosition(a.UpdatedAt, a.ID, b.UpdatedAt, b.ID)
			})
			slices.Sort(removed)
			data, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "method": "_session/list/changes",
				"params": map[string]any{"subscriptionId": id, "sessions": changed, "removed": removed},
			})
			if err != nil {
				return err
			}
			if _, err = fmt.Fprintf(w, "event: message\ndata: %s\n\n", data); err != nil {
				return nil
			}
			w.Flush()
		}
	}
}
