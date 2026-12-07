//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAdminUsagePrivacyBoundary(t *testing.T) {
	admin := client(t)
	from := url.QueryEscape(time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339))
	to := url.QueryEscape(time.Now().UTC().Format(time.RFC3339))
	path := "/admin/session-usage/dashboard?from=" + from + "&to=" + to + "&timezone=UTC"
	result := object(t, admin, path)

	allowedRoot := map[string]bool{
		"from": true, "to": true, "as_of": true, "is_partial": true,
		"timezone": true, "coverage_started_at": true, "summary": true, "trend": true,
	}
	for key := range result {
		if !allowedRoot[key] {
			t.Fatalf("admin usage exposed an unexpected dimension %q", key)
		}
	}
	for _, key := range []string{"from", "to", "as_of", "is_partial", "timezone", "summary", "trend"} {
		if _, ok := result[key]; !ok {
			t.Fatalf("admin usage omitted aggregate field %q", key)
		}
	}

	var summary map[string]json.RawMessage
	if err := json.Unmarshal(result["summary"], &summary); err != nil {
		t.Fatal("summary must be an object")
	}
	allowedSummary := map[string]bool{
		"runtime_seconds": true, "running_seconds": true, "suspended_seconds": true,
		"sessions": true, "peak_concurrent": true,
	}
	for key := range summary {
		if !allowedSummary[key] {
			t.Fatalf("runtime summary exposed an unexpected dimension %q", key)
		}
	}
	var trend []map[string]json.RawMessage
	if err := json.Unmarshal(result["trend"], &trend); err != nil {
		t.Fatal("trend must be an array")
	}
	allowedBucket := map[string]bool{
		"start": true, "runtime_seconds": true, "running_seconds": true,
		"suspended_seconds": true, "sessions": true, "peak_concurrent": true,
	}
	for _, bucket := range trend {
		for key := range bucket {
			if !allowedBucket[key] {
				t.Fatalf("runtime trend exposed an unexpected dimension %q", key)
			}
		}
	}

	var issued tokenStateCreateResponse
	request(t, admin, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"session:read"},
		"expires_at":  time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
	}, &issued, http.StatusCreated)
	if issued.Token.ID == "" || issued.PlaintextToken == "" {
		t.Fatal("restricted token creation did not return a credential")
	}
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, "/api-tokens/"+url.PathEscape(issued.Token.ID), nil, nil, http.StatusNoContent)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, admin.BaseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", issued.PlaintextToken)
	response, err := admin.HTTP.Do(req)
	if err != nil {
		t.Fatal("restricted-token admin usage request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("restricted token status=%d want=403", response.StatusCode)
	}
}
