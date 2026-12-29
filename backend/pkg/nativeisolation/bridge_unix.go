//go:build linux || darwin

package nativeisolation

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"time"
)

// The provisioner uses a virtual HTTP origin. Only the inherited channel
// reaches the manager, which authenticates and authorizes each request.
func listenControl(path string, upstream http.RoundTripper) (net.Listener, *http.Server, error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		_ = l.Close()
		return nil, nil, err
	}
	proxy := &httputil.ReverseProxy{Transport: upstream, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "https"
		p.Out.URL.Host = "manager"
		p.Out.Host = "manager"
	}}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == EgressPath {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})}
	return l, srv, nil
}

func runtimeBridge(path string) http.Handler {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	return &httputil.ReverseProxy{Transport: transport, FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "http"
		p.Out.URL.Host = "native-agent"
	}}
}
