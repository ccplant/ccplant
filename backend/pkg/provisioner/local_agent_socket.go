package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const defaultLocalAgentSocketPath = "/tmp/ccplant/agent.sock"

func localAgentSocketPath() string {
	if value := os.Getenv("AGENTAPI_LOCAL_SOCKET"); value != "" {
		return value
	}
	return nativeRuntimePath("agent", "agent.sock", defaultLocalAgentSocketPath)
}

func prepareLocalSocketPath(socketPath string) error {
	if !filepath.IsAbs(socketPath) {
		return fmt.Errorf("local agent socket path must be absolute")
	}
	dir := filepath.Dir(socketPath)
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create local agent socket directory: %w", err)
		}
	case err != nil:
		return fmt.Errorf("inspect local agent socket directory: %w", err)
	case !info.IsDir():
		return fmt.Errorf("local agent socket directory is not a directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict local agent socket directory permissions: %w", err)
	}

	info, err = os.Lstat(socketPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("inspect existing local agent socket: %w", err)
	case info.Mode()&os.ModeSocket == 0:
		return fmt.Errorf("refusing to replace non-socket local agent path")
	default:
		if err := os.Remove(socketPath); err != nil {
			return fmt.Errorf("remove stale local agent socket: %w", err)
		}
		return nil
	}
}

func unixSocketHTTPClient(socketPath string) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &http.Client{Transport: transport, Timeout: localAgentRequestTimeout}
}

// nativeControlTransport treats the manager URL as a virtual origin only.
// Never fall back to DNS, TCP, or an environment proxy.
type nativeControlTransport struct{ unix http.RoundTripper }

func (t nativeControlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "http" || req.URL.Host != "127.0.0.1:9080" || req.URL.User != nil {
		return nil, errors.New("unexpected isolated control origin")
	}
	return t.unix.RoundTrip(req)
}

// ConfigureNativeControlSocket is called before the isolated server starts.
func (s *Server) ConfigureNativeControlSocket(path string) {
	s.nativeControl = &http.Client{Transport: nativeControlTransport{unixSocketHTTPClient(path).Transport}, Timeout: 35 * time.Second, CheckRedirect: denyPersistenceRedirect}
	s.httpClient = s.nativeControl
}

func (s *Server) pullClient(ctx context.Context, caFile string) (*http.Client, error) {
	if s.nativeControl != nil {
		return s.nativeControl, nil
	}
	return newPullHTTPClient(ctx, caFile)
}
