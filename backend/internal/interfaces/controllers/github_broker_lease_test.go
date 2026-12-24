package controllers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestBrokerLeaseReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		faults                []error
		wantStatus, wantReads int
	}{
		{"missing lease", nil, http.StatusUnauthorized, 1},
		{"revoked after transient failure", []error{io.ErrUnexpectedEOF}, http.StatusUnauthorized, 2},
		{"persistent transient failure", []error{io.ErrUnexpectedEOF, io.ErrUnexpectedEOF}, http.StatusServiceUnavailable, 2},
		{"remote libSQL transient failure", []error{kvstore.ErrTransientRead, kvstore.ErrTransientRead}, http.StatusServiceUnavailable, 2},
		{"remote libSQL recovers", []error{kvstore.ErrTransientRead}, http.StatusOK, 2},
		{"permanent failure", []error{errors.New("storage failed")}, http.StatusServiceUnavailable, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			reads := 0
			client.PrependReactor("get", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
				if action.(ktesting.GetAction).GetName() != brokerLeaseSecretName("fixture") {
					return false, nil, nil
				}
				reads++
				if reads <= len(tc.faults) {
					return true, nil, tc.faults[reads-1]
				}
				return false, nil, nil
			})
			controller := NewGitHubConnectionsController(client, "test", "")
			if tc.wantStatus == http.StatusOK {
				ctx := context.Background()
				connection := githubConnection{ID: "connection", Enabled: true, TestMode: true, Organizations: []string{"acme"}}
				require.NoError(t, controller.saveConnection(ctx, connection, "", ""))
				lease := githubBrokerLease{
					SessionID: "fixture", ConnectionID: connection.ID, Repository: "acme/repo",
					TokenHash: brokerLeaseTokenHash("fixture"), ExpiresAt: time.Now().Add(24 * time.Hour),
				}
				require.NoError(t, controller.createObject(ctx, brokerLeaseSecretName("fixture"), githubBrokerLeaseLabel, lease, nil))
			}
			e := echo.New()
			e.GET("/internal/sessions/:sessionId/github-credentials", controller.BrokerCredentials)
			request := httptest.NewRequest(http.MethodGet, "/internal/sessions/fixture/github-credentials", nil)
			request.Header.Set("Authorization", "Bearer fixture")
			response := httptest.NewRecorder()
			e.ServeHTTP(response, request)
			require.Equal(t, tc.wantStatus, response.Code)
			require.Equal(t, tc.wantReads, reads)
		})
	}
}

func TestBrokerLeaseReadCancellationRetainsSlotUntilStorageReturns(t *testing.T) {
	client := fake.NewSimpleClientset()
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	client.PrependReactor("get", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		close(started)
		<-release
		return true, nil, io.ErrUnexpectedEOF
	})
	controller := NewGitHubConnectionsController(client, "test", "")
	controller.brokerLeaseReads = make(chan struct{}, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readDone := make(chan error, 1)
	go func() {
		_, _, err := controller.readBrokerLease(ctx, "fixture")
		readDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("lease read did not enter storage")
	}
	cancel()
	select {
	case err := <-readDone:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("lease read did not return while storage was blocked")
	}
	require.Len(t, controller.brokerLeaseReads, 1)
	waitCtx, finishWait := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer finishWait()
	_, _, err := controller.readBrokerLease(waitCtx, "second-fixture")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, controller.brokerLeaseReads, 1)
}

func TestBrokerLeaseReadDeadlineReturnsServiceUnavailable(t *testing.T) {
	client := fake.NewSimpleClientset()
	release := make(chan struct{})
	defer close(release)
	client.PrependReactor("get", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		<-release
		return true, nil, io.ErrUnexpectedEOF
	})
	controller := NewGitHubConnectionsController(client, "test", "")
	e := echo.New()
	e.GET("/internal/sessions/:sessionId/github-credentials", controller.BrokerCredentials)
	request := httptest.NewRequest(http.MethodGet, "/internal/sessions/fixture/github-credentials", nil)
	request.Header.Set("Authorization", "Bearer fixture")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		e.ServeHTTP(response, request)
		close(done)
	}()
	select {
	case <-done:
		require.Equal(t, http.StatusServiceUnavailable, response.Code)
		require.Len(t, controller.brokerLeaseReads, 1)
	case <-time.After(7 * time.Second):
		t.Fatal("broker request exceeded the lease read deadline while storage was blocked")
	}
}
