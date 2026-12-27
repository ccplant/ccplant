//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestDeliveryPermissions(t *testing.T) {
	admin := client(t)
	var token tokenStateCreateResponse
	request(t, admin, http.MethodPost, "/api-tokens", map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": []string{"session:read", "session:create"}, "expires_at": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}, &token, 201)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("missing API token")
	}
	cleanupAuthorizationResource(t, admin, "/api-tokens/"+url.PathEscape(token.Token.ID))
	const root = "/internal/slack-worker"
	for _, c := range []*apitest.Client{admin, admin.WithBearer(token.PlaintextToken)} {
		request(t, c, "GET", "/user/info", nil, nil, 200)
		for _, suffix := range []string{"/deliveries?trace_id=fixture", "/deliveries/fixture"} {
			request(t, c, "GET", root+suffix, nil, nil, 401)
		}
		for _, suffix := range []string{"/sessions/fixture/deliveries/agent", "/sessions/fixture/deliveries/slack", "/deliveries/claim", "/deliveries/fixture/dispatch", "/deliveries/fixture/complete", "/deliveries/fixture/fail", "/deliveries/fixture/retry"} {
			request(t, c, "POST", root+suffix, map[string]any{"owner": "fixture", "generation": 1}, nil, 401)
		}
	}
}

// The preview deploy job holds the only Slack-worker credential. Exercise the
// authenticated half there, without requiring a live Manager for this check.
func checkDeliveryWorker(t *testing.T, c *apitest.Client, worker string) {
	t.Helper()
	const base = "/internal/slack-worker/deliveries"
	var trace deliveryTraceObservation
	id := apitest.UniqueName()
	requestSlackWorker(t, c, worker, "GET", base+"?trace_id="+url.QueryEscape(id), nil, &trace, 200)
	if trace.TraceID != id || len(trace.Deliveries)+len(trace.Events) != 0 {
		t.Fatal("unrelated trace visible")
	}
	requestSlackWorker(t, c, worker, "GET", base+"/"+id, nil, nil, 404)
	for _, action := range []string{"dispatch", "complete", "retry", "fail"} {
		requestSlackWorker(t, c, worker, "POST", base+"/"+id+"/"+action, map[string]any{"owner": "fixture", "generation": 1, "lease_proof": "missing"}, nil, 409)
	}
	requestSlackWorker(t, c, worker, "POST", base+"/claim", map[string]any{"owner": "fixture", "destinations": []string{"other"}}, nil, 409)
}
