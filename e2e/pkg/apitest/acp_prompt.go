package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ACPPrompt keeps cancellation bound to the route and ACP session used for a prompt.
type ACPPrompt struct {
	client   *Client
	path     string
	bridgeID string
}

// SendACPTextPrompt resolves the current ACP session for each attempt. The
// public session ID selects the HTTP route, including after template restore.
func (c *Client) SendACPTextPrompt(ctx context.Context, publicID string, requestID int64, text string) (*ACPPrompt, error) {
	path := "/" + url.PathEscape(publicID)
	var session struct {
		ID string `json:"sessionId"`
	}
	if err := c.Do(ctx, http.MethodGet, path+"/session", nil, &session, http.StatusOK); err != nil {
		return nil, fmt.Errorf("resolve ACP session: %w", err)
	}
	if strings.TrimSpace(session.ID) == "" {
		return nil, fmt.Errorf("ACP bridge returned no sessionId")
	}
	p := &ACPPrompt{client: c, path: path + "/rpc", bridgeID: session.ID}
	body := map[string]any{
		"jsonrpc": "2.0", "id": requestID, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": p.bridgeID,
			"prompt":    []map[string]string{{"type": "text", "text": text}},
		},
	}
	if err := p.send(ctx, body, http.StatusOK, http.StatusAccepted); err != nil {
		return nil, err
	}
	return p, nil
}

// Cancel sends a notification to the same bridge without resolving a replacement.
func (p *ACPPrompt) Cancel(ctx context.Context) error {
	return p.send(ctx, map[string]any{
		"jsonrpc": "2.0", "method": "session/cancel",
		"params": map[string]string{"sessionId": p.bridgeID},
	}, http.StatusOK)
}

func (p *ACPPrompt) send(ctx context.Context, body map[string]any, statuses ...int) error {
	var reply struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := p.client.Do(ctx, http.MethodPost, p.path, body, &reply, statuses...); err != nil {
		return fmt.Errorf("%s: %w", body["method"], err)
	}
	if reply.Error != nil {
		return fmt.Errorf("%s rejected with RPC code %d", body["method"], reply.Error.Code)
	}
	return nil
}
