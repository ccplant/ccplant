//go:build e2e

package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestHeartbeatAdmission(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	var pending struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		RegistrationToken string `json:"registration_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]string{
		"name": name, "scope": "user",
	}, &pending, http.StatusCreated)
	if pending.Manager.ID == "" {
		t.Fatal("manager ID is missing")
	}
	id := url.PathEscape(pending.Manager.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/session-managers/"+id, nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete temporary manager: %v", err)
		}
	})
	var enrolled struct {
		ConnectionToken string `json:"connection_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/enroll", map[string]string{
		"instance_id": name, "registration_token": pending.RegistrationToken,
	}, &enrolled, http.StatusOK)
	if enrolled.ConnectionToken == "" {
		t.Fatal("manager connection token is missing")
	}

	endpoint := strings.TrimRight(os.Getenv("E2E_TARGET_API_URL"), "/") + "/internal/session-managers/" + id + "/heartbeat"
	httpClient := &http.Client{Timeout: 12 * time.Second}
	send := func(ctx context.Context, body io.Reader) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+enrolled.ConnectionToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		response, err := io.ReadAll(resp.Body)
		if err == nil && resp.StatusCode == http.StatusServiceUnavailable &&
			!strings.Contains(string(response), "session manager heartbeat is busy") {
			err = errors.New("503 did not come from heartbeat admission")
		}
		return resp.StatusCode, err
	}
	type result struct {
		status int
		err    error
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	body, writer := io.Pipe()
	defer writer.Close()
	firstDone := make(chan result, 1)
	go func() {
		status, err := send(firstCtx, body)
		firstDone <- result{status, err}
	}()
	go func() {
		// Keep the first request's JSON incomplete so its handler stays active.
		_, _ = io.WriteString(writer, `{"local_runner_ids":[`)
	}()
	admissionTimer := time.NewTimer(6 * time.Second)
	defer admissionTimer.Stop()
	probe := time.NewTicker(100 * time.Millisecond)
	defer probe.Stop()
overlap:
	for {
		select {
		case first := <-firstDone:
			t.Fatalf("first heartbeat ended early: HTTP %d, %v", first.status, first.err)
		case <-admissionTimer.C:
			t.Fatal("no overlapping heartbeat returned 503")
		case <-probe.C:
			status, err := send(ctx, nil)
			if err != nil || (status != http.StatusOK && status != http.StatusServiceUnavailable) {
				t.Fatalf("overlapping heartbeat = HTTP %d, %v", status, err)
			}
			if status == http.StatusServiceUnavailable {
				break overlap
			}
		}
	}
	cancelFirst()
	_ = writer.Close()
	for {
		status, err := send(ctx, nil)
		if err != nil || status != http.StatusServiceUnavailable {
			if err != nil || status != http.StatusOK {
				t.Fatalf("heartbeat after disconnect = HTTP %d, %v, want 200", status, err)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}
