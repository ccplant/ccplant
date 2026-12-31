package services

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"
)

func TestRestartResumingPreservesWorkerDeadline(t *testing.T) {
	f := newSnapshotMarkerFixture(t, http.StatusNoContent)
	deadline := time.Now().Add(3 * time.Minute)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	m, ks := f.manager, f.session
	svc, err := f.client.CoreV1().Services("test-ns").Get(ctx, ks.ServiceName(), metav1.GetOptions{})
	require.NoError(t, err)
	owner, err := m.claimRestart(ctx, svc, "request", "stopping")
	require.NoError(t, err)
	require.NoError(t, m.setRestartPhase(owner, ks, "request", "resuming"))
	resuming, err := m.ownedRestart(owner, ks)
	require.NoError(t, err)
	require.Equal(t, "resuming", resuming.Annotations[restartPhaseAnnotation])
	require.Equal(t, deadline.UTC().Format(time.RFC3339Nano), resuming.Annotations[restartExpiry])
	_, err = m.claimRestart(ctx, resuming, "competitor", "stopping")
	require.ErrorIs(t, err, errSessionRestartInProgress)
	require.NoError(t, m.setRestartPhase(owner, ks, "request", "ready"))
}

func TestRestartRecoveryManager(t *testing.T) {
	for _, tc := range []struct{ phase, status, want string }{
		{"resuming", `{"status":"ready","restart_id":"key"}`, "ready"},
		{"resuming", `{"status":"ready","restart_id":"other"}`, "failed"},
		{"stopping", `{"status":"paused"}`, "failed"},
		{"pausing", `{"status":"paused"}`, "process_paused"},
	} {
		t.Run(tc.phase+"-"+tc.want, func(t *testing.T) {
			f := newSnapshotMarkerFixture(t, http.StatusNoContent)
			ctx := t.Context()
			m, ks := f.manager, f.session
			svcs := f.client.CoreV1().Services("test-ns")
			get := func() *corev1.Service {
				svc, err := svcs.Get(ctx, ks.ServiceName(), metav1.GetOptions{})
				require.NoError(t, err)
				return svc
			}
			saved := f.stored(t)
			saved.Restart = true
			saved.Session.ResumeFrom = saved.Session.ID
			saved.Paused = tc.phase != "resuming"
			if !saved.Paused {
				saved.RestartID = "key"
			}
			require.NoError(t, m.PrepareSessionResume(ctx, ks.ID(), &saved))
			svc := get()
			svc.Annotations = map[string]string{restartRequestAnnotation: "key", restartOwner: "dead", restartGeneration: "3", restartExpiry: time.Unix(1, 0).UTC().Format(time.RFC3339Nano), restartHoldAnnotation: "true", restartPhaseAnnotation: tc.phase}
			_, err := svcs.Update(ctx, svc, metav1.UpdateOptions{})
			require.NoError(t, err)
			failedWrite := false
			f.client.PrependReactor("update", "services", func(a ktesting.Action) (bool, runtime.Object, error) {
				if !failedWrite && a.(ktesting.UpdateAction).GetObject().(*corev1.Service).Annotations[restartPhaseAnnotation] == tc.want {
					failedWrite = true
					return true, nil, errors.New("terminal write failed")
				}
				return false, nil, nil
			})
			m.restartHTTPClient = &http.Client{Transport: restartRoundTripper(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", r.Method)
				require.Equal(t, "/status", r.URL.Path)
				stale := context.WithValue(ctx, restartLeaseKey{}, restartLease{"key", "dead", "3"})
				require.ErrorIs(t, m.setRestartPhase(stale, ks, "key", "ready"), errRestartLost)
				require.ErrorIs(t, m.setRestartPhase(stale, ks, "key", "failed"), errRestartLost)
				_, err := m.claimRestart(ctx, get(), "competitor", "stopping")
				require.ErrorIs(t, err, errSessionRestartInProgress)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.status))}, nil
			})}
			if tc.phase == "pausing" {
				err = m.ReconcileRestart(ctx, ks.ID(), "key", true)
			} else {
				err = m.RestartSession(ctx, ks.ID(), "key", &saved)
			}
			if tc.want == "failed" {
				require.ErrorContains(t, err, "retry")
			} else {
				require.NoError(t, err)
			}
			require.True(t, failedWrite)
			a := get().Annotations
			require.Equal(t, tc.want, a[restartPhaseAnnotation])
			require.Equal(t, "4", a[restartGeneration])
			require.Empty(t, a[restartOwner])
			require.Equal(t, tc.want != "ready", a[restartHoldAnnotation] == "true")
			require.True(t, f.deploymentExists(t))
			require.Empty(t, f.checkpointRawQueries)
		})
	}
}

func TestRestartTerminalWriteExhaustion(t *testing.T) {
	for _, terminal := range []string{"process_paused", "ready", "paused"} {
		t.Run(terminal, func(t *testing.T) {
			f := newSnapshotMarkerFixture(t, http.StatusNoContent)
			ctx := t.Context()
			m, ks := f.manager, f.session
			svcs := f.client.CoreV1().Services("test-ns")
			get := func() *corev1.Service {
				svc, err := svcs.Get(ctx, ks.ServiceName(), metav1.GetOptions{})
				require.NoError(t, err)
				return svc
			}
			if terminal == "paused" {
				require.NoError(t, m.SuspendSession(ctx, ks.ID()))
			}
			attempts, pauses, starts := 0, 0, 0
			f.client.PrependReactor("update", "services", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.(ktesting.UpdateAction).GetObject().(*corev1.Service).Annotations[restartPhaseAnnotation] == terminal {
					attempts++
					if attempts <= 6 {
						return true, nil, errors.New("terminal store offline")
					}
				}
				return false, nil, nil
			})
			m.restartHTTPClient = &http.Client{Transport: restartRoundTripper(func(r *http.Request) (*http.Response, error) {
				body := `{"status":"paused"}`
				switch r.URL.Path {
				case "/pause":
					pauses++
				case "/restart":
					starts++
				case "/status":
					if starts > 0 {
						body = `{"status":"ready","restart_id":"key"}`
					}
				default:
					t.Fatalf("unexpected runtime call %s", r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			pause := terminal != "ready"
			err := m.PauseRequest(ctx, ks.ID(), "key", ks.ProvisionSettings())
			if !pause {
				require.NoError(t, err)
				next := f.stored(t)
				err = m.RestartSession(ctx, ks.ID(), "key", &next)
			}
			require.ErrorIs(t, err, repositories.ErrRestartOutcomeUnknown)
			for _, expected := range []int{3, 6} {
				require.Equal(t, expected, attempts)
				svc := get()
				require.Equal(t, "true", svc.Annotations[restartHoldAnnotation])
				require.Equal(t, "key", svc.Annotations[restartRequestAnnotation])
				require.NotEmpty(t, svc.Annotations[restartOwner])
				require.ErrorIs(t, m.ReconcileRestart(ctx, ks.ID(), "key", pause), repositories.ErrRestartOutcomeUnknown)
				// Advance the fake Service lease without waiting for the worker timeout.
				svc.Annotations[restartExpiry] = time.Unix(1, 0).UTC().Format(time.RFC3339Nano)
				_, err = svcs.Update(ctx, svc, metav1.UpdateOptions{})
				require.NoError(t, err)
				err = m.ReconcileRestart(ctx, ks.ID(), "key", pause)
				if expected == 3 {
					require.ErrorIs(t, err, repositories.ErrRestartOutcomeUnknown)
				}
			}
			require.NoError(t, err)
			require.Equal(t, 7, attempts)
			a := get().Annotations
			require.Equal(t, terminal, a[restartPhaseAnnotation])
			require.Equal(t, pause, a[restartHoldAnnotation] == "true")
			require.Empty(t, a[restartOwner])
			if terminal == "paused" {
				require.Zero(t, pauses)
			} else {
				require.Equal(t, 1, pauses)
			}
			require.Len(t, f.checkpointRawQueries, 1)
			if pause {
				require.Zero(t, starts)
			} else {
				require.Equal(t, 1, starts)
			}
		})
	}
}
