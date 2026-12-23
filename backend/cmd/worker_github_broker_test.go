package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
)

func TestGitHubBrokerCleanupRetriesAtNextInterval(t *testing.T) {
	requests := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/worker/github-broker/cleanup" ||
			r.Header.Get("Authorization") != "Bearer worker-test" {
			t.Error("unexpected worker cleanup request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		select {
		case requests <- struct{}{}:
		default:
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		runGitHubBrokerCleanup(ctx, controlapi.NewSessionManager(server.URL, "worker-test"), 20*time.Millisecond)
	}()
	for range 2 {
		select {
		case <-requests:
		case <-ctx.Done():
			t.Fatal("worker did not retry cleanup")
		}
	}
	cancel()
	<-stopped
}
