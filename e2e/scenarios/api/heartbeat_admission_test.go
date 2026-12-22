//go:build e2e

package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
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
	transport := &http.Transport{ExpectContinueTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	send := func(ctx context.Context, body io.Reader, expectContinue bool) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+enrolled.ConnectionToken)
		if expectContinue {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Expect", "100-continue")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, err = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	body, writer := io.Pipe()
	defer writer.Close()
	admitted := make(chan struct{}, 1)
	firstCtx = httptrace.WithClientTrace(firstCtx, &httptrace.ClientTrace{
		Got100Continue: func() { admitted <- struct{}{} },
	})
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = send(firstCtx, body, true)
	}()
	select {
	case <-admitted:
	case <-firstDone:
		t.Fatal("first heartbeat returned before the API began reading its body")
	case <-ctx.Done():
		t.Fatal("API did not return 100 Continue")
	}

	status, err := send(ctx, nil, false)
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("overlapping heartbeat = HTTP %d, %v, want 503", status, err)
	}
	cancelFirst()
	_ = writer.Close()
	for {
		status, err = send(ctx, nil, false)
		if err != nil || status != http.StatusServiceUnavailable {
			if err != nil || status != http.StatusOK {
				t.Fatalf("heartbeat after disconnect = HTTP %d, %v, want 200", status, err)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}
