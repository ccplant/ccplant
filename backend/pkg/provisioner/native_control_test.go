package provisioner

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestPrivateLaunchAndParentRuntime(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "L_test")
	dir := t.TempDir()
	path := filepath.Join(dir, "control.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer L_test" {
			t.Error("invalid control request")
		}
		switch r.URL.RequestURI() {
		case "/internal/session-runtime/test/status?generation=1", "/_native/start":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}), ReadHeaderTimeout: time.Second}
	defer func() { _ = srv.Close() }()
	go func() { _ = srv.Serve(l) }()
	s := NewWithSocket(filepath.Join(dir, "provisioner.sock"), "")
	s.ConfigureNativeControlSocket(path)
	cfg := &sessionsettings.ParentRuntimeConfig{Enabled: true, Endpoint: "http://127.0.0.1:9080", SessionID: "test", Token: "L_test", Generation: 1}
	if err = s.confirmRuntimeStart(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Endpoint = "http://other.invalid"
	if err = s.confirmRuntimeStart(t.Context(), cfg); err == nil {
		t.Fatal("accepted foreign origin")
	}
	gate := filepath.Join(dir, "gate")
	if err = os.WriteFile(gate, []byte{1}, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(gate)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s.SetNativeLaunchFence(f)
	cmd := exec.Command("true")
	if err = s.startIsolatedAgent(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
