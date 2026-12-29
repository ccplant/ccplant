//go:build linux || darwin

package nativeisolation

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/provisioner"
)

func TestPrivateControlClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()
	var connected, claimed atomic.Bool
	go serveChannel(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer L_test" || r.Host != "manager" || r.ProtoMajor != 2 {
			t.Error("invalid forwarded request")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /internal/session-provisioners/connect":
			connected.Store(true)
		case "GET /internal/session-provisioners/test/provision-requests":
			if !connected.Load() || r.URL.Query().Get("pod_name") != "test" {
				t.Error("invalid claim")
			}
			claimed.Store(true)
			_, _ = w.Write([]byte(`{"request_id":"rev"}`))
			return
		case "POST /internal/session-provisioners/test/provision-requests/rev/status":
			if !claimed.Load() {
				t.Error("missing claim")
			}
			cancel()
		default:
			t.Errorf("unexpected route %s", r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream, err := channelClient(b)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "control.sock")
	l, srv, err := listenControl(path, upstream)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(l) }()
	s := provisioner.NewWithSocket(filepath.Join(filepath.Dir(path), "provisioner.sock"), "")
	s.ConfigureNativeControlSocket(path)
	err = provisioner.RunPullClient(ctx, s, provisioner.PullClientConfig{ProxyURL: "http://127.0.0.1:9080", SessionID: "test", PodName: "test", Token: "L_test"})
	if err != context.Canceled {
		t.Fatal(err)
	}
}

func TestPrivateRuntimeChannel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/status?test=1" {
			t.Error(r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}), ReadHeaderTimeout: time.Second}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(l) }()
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()
	go serveChannel(a, runtimeBridge(path))
	tr, err := channelClient(b)
	if err != nil {
		t.Fatal(err)
	}
	client := http.Client{Transport: tr, Timeout: 5 * time.Second}
	resp, err := client.Get("https://runtime/status?test=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatal(resp.Status)
	}
}
