package services

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParallelStockCountsWhenParentDoesNotRespond(t *testing.T) {
	manager := newWorkloadTestManager(t, false)
	started := make(chan struct{})
	release := make(chan struct{})
	var requests atomic.Int32
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer parent.Close()
	defer close(release)
	manager.ConfigureSessionRunnerPool(parent.URL, "manager-a", "test-token", "test-pool")

	results := make(chan error, 2)
	for _, dind := range []bool{false, true} {
		go func() {
			_, err := manager.CountStockSessionsForPool(context.Background(), "test-pool", dind)
			results <- err
		}()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("parent never received a stock count request")
	}
	select {
	case err := <-results:
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("expected the other count to return HTTP 503, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("parallel stock count did not reach the parent")
	}
	select {
	case err := <-results:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected the stalled request to reach its deadline, got %v", err)
		}
	case <-time.After(runnerParentRequestTimeout + 2*time.Second):
		t.Fatal("stalled stock count did not return")
	}
}
