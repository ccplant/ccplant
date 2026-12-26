package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newSlackProxyCmd() *cobra.Command {
	var port int
	cmd := &cobra.Command{
		Use:   "slack-proxy",
		Short: "Expose the session Slack Web API socket on localhost for SDKs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			socket, ok := strings.CutPrefix(os.Getenv("AGENTAPI_PROXY_ENDPOINT"), "unix://")
			if !ok || !strings.HasPrefix(socket, "/") {
				return errors.New("the session provisioner Unix socket is unavailable")
			}
			listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				return err
			}
			defer func() { _ = listener.Close() }()
			address := listener.Addr().String()
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			proxy := &httputil.ReverseProxy{
				Transport: &http.Transport{
					DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
						return dialer.DialContext(ctx, "unix", socket)
					},
				},
				Rewrite: func(r *httputil.ProxyRequest) {
					r.Out.URL.Scheme = "http"
					r.Out.URL.Host = "unix"
					r.Out.URL.Path = "/slack" + r.In.URL.Path
					r.Out.URL.RawPath = ""
					r.Out.Host = "unix"
					r.Out.Header.Del("Authorization")
					r.Out.Header.Del("Cookie")
				},
			}
			server := &http.Server{
				ReadHeaderTimeout: 5 * time.Second,
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Host != address || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if !strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(strings.TrimPrefix(r.URL.Path, "/api/"), "/") {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					proxy.ServeHTTP(w, r)
				}),
			}
			defer func() { _ = server.Close() }()
			stop := context.AfterFunc(cmd.Context(), func() { _ = server.Close() })
			defer stop()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "http://%s/api/\n", address)
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "Local port (0 selects an available port)")
	return cmd
}
