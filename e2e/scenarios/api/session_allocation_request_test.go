//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

const sessionManagerRoutePrefix = "/internal/session-manager/v1"

type sessionManagerTestClient struct {
	baseURL string
	token   string
	http    *http.Client
}

type allocationRequest struct {
	AllocationID string `json:"allocation_id"`
	Generation   int64  `json:"generation"`
	SessionID    string `json:"session_id"`
	ManagerID    string `json:"manager_id"`
	Status       string `json:"status"`
}

func sessionManagerClient(t *testing.T) *sessionManagerTestClient {
	t.Helper()
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_API_URL")), "/")
	token := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_API_TOKEN"))
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("E2E_SESSION_MANAGER_API_URL must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	if token == "" {
		t.Fatal("E2E_SESSION_MANAGER_API_TOKEN is required")
	}
	return &sessionManagerTestClient{
		baseURL: baseURL + sessionManagerRoutePrefix,
		token:   token,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *sessionManagerTestClient) do(ctx context.Context, method, path string, input, output any) (int, error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return 0, fmt.Errorf("encode request")
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, fmt.Errorf("create request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s request failed", method)
	}
	defer res.Body.Close()
	if output != nil && res.StatusCode >= 200 && res.StatusCode < 300 && res.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output); err != nil {
			return res.StatusCode, fmt.Errorf("decode response")
		}
	}
	return res.StatusCode, nil
}

func requireManagerStatus(t *testing.T, got int, want ...int) {
	t.Helper()
	for _, status := range want {
		if got == status {
			return
		}
	}
	t.Fatalf("session-manager API returned HTTP %d; expected %v", got, want)
}

// TestSessionAllocationRequestStateMachine exercises the real Kubernetes-backed
// allocation queue through its private API. It deliberately avoids /start: that
// path primarily observes the runner-allocation state machine, not this one.
func TestSessionAllocationRequestStateMachine(t *testing.T) {
	c := sessionManagerClient(t)
	sessionID := apitest.UniqueName()
	managerID := apitest.UniqueName()
	allocationPath := "/allocations/external/" + url.PathEscape(sessionID)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	status, err := c.do(ctx, http.MethodPost, allocationPath, map[string]any{
		"manager_id":         managerID,
		"provision_settings": map[string]any{},
		"request": map[string]any{
			"user_id": "e2e-session-allocation-state-machine",
			"scope":   "user",
		},
	}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusAccepted)

	cleaned := false
	t.Cleanup(func() {
		if cleaned {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		status, err := c.do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID)+"/pending-allocation", nil, nil)
		if err != nil || (status != http.StatusOK && status != http.StatusNotFound) {
			t.Errorf("cleanup allocation failed with HTTP %d: %v", status, err)
		}
		_, _ = c.do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID)+"/provision-request", nil, nil)
	})

	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	status, err = c.do(ctx, http.MethodPost, allocationPath+"/result", map[string]any{
		"status":               "assigned",
		"allocated_session_id": "must-not-complete-before-claim",
	}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusInternalServerError)

	type claimResult struct {
		status     int
		allocation allocationRequest
		err        error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for range 2 {
		go func() {
			ready.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var allocation allocationRequest
			status, err := c.do(ctx, http.MethodGet, "/allocations/external/next?manager_id="+url.QueryEscape(managerID), nil, &allocation)
			results <- claimResult{status: status, allocation: allocation, err: err}
		}()
	}
	ready.Wait()
	close(start)

	var winner allocationRequest
	claims := 0
	empty := 0
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		switch result.status {
		case http.StatusOK:
			claims++
			winner = result.allocation
			if result.allocation.SessionID != sessionID || result.allocation.ManagerID != managerID || result.allocation.Status != "allocating" {
				t.Fatalf("claimed allocation does not match request: session=%q manager=%q status=%q", result.allocation.SessionID, result.allocation.ManagerID, result.allocation.Status)
			}
		case http.StatusNoContent:
			empty++
		default:
			t.Fatalf("claim returned HTTP %d; expected 200 or 204", result.status)
		}
	}
	if claims != 1 || empty != 1 {
		t.Fatalf("concurrent claim must have one winner and one empty result; winners=%d empty=%d", claims, empty)
	}

	if winner.AllocationID == "" || winner.Generation <= 0 {
		t.Fatal("missing claim identity")
	}
	for _, test := range []struct {
		manager, id string
		generation  int64
	}{
		{managerID + "-other", winner.AllocationID, winner.Generation},
		{managerID, winner.AllocationID + "-other", winner.Generation},
		{managerID, winner.AllocationID, winner.Generation + 1},
	} {
		ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
		status, err = c.do(ctx, http.MethodPost, allocationPath+"/result", map[string]any{"status": "error", "manager_id": test.manager, "allocation_id": test.id, "generation": test.generation}, nil)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		requireManagerStatus(t, status, http.StatusConflict, http.StatusInternalServerError)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	status, err = c.do(ctx, http.MethodPost, allocationPath+"/result", map[string]any{"status": "assigned", "allocation_id": winner.AllocationID, "generation": winner.Generation, "manager_id": managerID}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusInternalServerError)

	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	status, err = c.do(ctx, http.MethodPost, allocationPath+"/result", map[string]any{
		"status":     "assigned",
		"manager_id": managerID, "allocation_id": winner.AllocationID, "generation": winner.Generation,
		"allocated_session_id": "e2e-assigned-" + sessionID,
	}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusOK)

	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	status, err = c.do(ctx, http.MethodPost, allocationPath+"/result", map[string]any{
		"status":               "assigned",
		"allocated_session_id": "must-not-complete-twice",
	}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusInternalServerError)

	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	status, err = c.do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID)+"/provision-request", nil, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	requireManagerStatus(t, status, http.StatusNoContent)
	cleaned = true
}
