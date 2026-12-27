package esmcontrol

import (
	"bytes"
	"context"
	"net/http"
)

const RuntimeLifecyclePath = "/internal/runtime-lifecycle"

type lifecycleKey struct{}
type lifecycleTarget struct {
	session, runner string
	body            []byte
}

// NewLifecycleRequest pins the authorized action before it crosses the queue.
func NewLifecycleRequest(ctx context.Context, session, runner string, body []byte) (*http.Request, error) {
	target := lifecycleTarget{session, runner, bytes.Clone(body)}
	return http.NewRequestWithContext(context.WithValue(ctx, lifecycleKey{}, target), http.MethodPost, "http://session.local"+RuntimeLifecyclePath, bytes.NewReader(body))
}

func (c *Command) BindLifecycle(req *http.Request) bool {
	target, ok := req.Context().Value(lifecycleKey{}).(lifecycleTarget)
	if !ok || target.session == "" || target.runner == "" || c.ManagerID != target.session || c.SessionID != target.session || c.RemoteSessionID != target.runner || c.Method != http.MethodPost || c.Path != RuntimeLifecyclePath || c.RawQuery != "" || len(c.Body) == 0 || !bytes.Equal(c.Body, target.body) {
		return false
	}
	c.Headers = nil
	return true
}
