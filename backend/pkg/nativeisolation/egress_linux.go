//go:build linux

package nativeisolation

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/netutil"
)

const targetHeader = "X-Native-Target"
const maxTunnels = 32

var dnsLabel = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")

func validHost(host string) bool {
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	last := labels[len(labels)-1]
	if last[0] < 'A' {
		return false
	}
	switch strings.ToLower(last) {
	case "localhost", "local", "internal", "invalid", "test", "example", "onion", "alt", "arpa", "home", "lan", "corp":
		return false
	}
	return true
}

var specialNetworks = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, s := range strings.Fields(`
 0.0.0.0/8 100.64.0.0/10 168.63.129.16/32 169.254.0.0/16 192.0.0.0/24 192.0.2.0/24
 192.31.196.0/24 192.52.193.0/24 192.88.99.0/24 192.175.48.0/24
 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4
 2001::/23 2001:db8::/32 2002::/16 2620:4f:8000::/48 3fff::/20
 `) {
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	return prefixes
}()

func publicAddress(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	if ip.Is6() && ip.As16()[0]>>5 != 1 {
		return false
	} // Only 2000::/3.
	for _, p := range specialNetworks {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

type egressHandler struct {
	allowed map[string]bool
	slots   chan struct{}
	lookup  func(context.Context, string, string) ([]netip.Addr, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

func NewEgressHandler(hosts []string) (http.Handler, error) {
	if len(hosts) == 0 {
		return nil, nil
	}
	h := &egressHandler{allowed: make(map[string]bool), slots: make(chan struct{}, maxTunnels),
		lookup: (&net.Resolver{PreferGo: true, StrictErrors: true}).LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	for _, host := range hosts {
		if !validHost(host) {
			return nil, errors.New("invalid egress DNS name")
		}
		h.allowed[strings.ToLower(host)] = true
	}
	return h, nil
}

func (h *egressHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := r.Header.Get(targetHeader)
	host, port, err := net.SplitHostPort(target)
	if r.ProtoMajor != 2 || r.Method != "POST" || r.RequestURI != EgressPath || len(r.Header.Values(targetHeader)) != 1 ||
		err != nil || port != "443" || target != host+":443" || !validHost(host) || !h.allowed[strings.ToLower(host)] {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ips, err := h.lookup(ctx, "ip", host+".")
	if err != nil || len(ips) == 0 {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for _, ip := range ips {
		for _, addr := range local {
			prefix, e := netip.ParsePrefix(addr.String())
			if e != nil || prefix.Addr().Unmap() == ip.Unmap() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		if !publicAddress(ip.Unmap()) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	// CONNECT clients wait for success before sending the TLS handshake.
	w.WriteHeader(http.StatusOK)
	if http.NewResponseController(w).Flush() != nil {
		return
	}
	stop := context.AfterFunc(ctx, func() { _ = r.Body.Close() })
	hello := clientHello(r.Body, host)
	if !stop() || hello == nil {
		return
	}
	conn, err := h.dial(ctx, "tcp", netip.AddrPortFrom(ips[0].Unmap(), 443).String())
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(30 * time.Minute)
	if conn.SetDeadline(deadline) != nil || http.NewResponseController(w).SetWriteDeadline(deadline) != nil {
		return
	}
	defer context.AfterFunc(r.Context(), func() { _ = conn.Close() })()
	done := make(chan struct{})
	defer func() { _ = conn.Close(); _ = r.Body.Close(); <-done }()
	go func() {
		defer close(done)
		_, _ = io.Copy(conn, io.MultiReader(bytes.NewReader(hello), r.Body))
		_ = conn.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// Let crypto/tls parse fragmented records. Abort before sending anything,
// then replay the original bytes to preserve end-to-end TLS.
type helloReader struct {
	net.Conn
	input io.Reader
}

func (c helloReader) Read(p []byte) (int, error) { return c.input.Read(p) }
func (helloReader) Write([]byte) (int, error)    { return 0, io.ErrClosedPipe }

func clientHello(r io.Reader, host string) []byte {
	var buf bytes.Buffer
	var ok bool
	c := helloReader{input: io.TeeReader(io.LimitReader(r, 128<<10), &buf)}
	server := tls.Server(c, &tls.Config{GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		ok = validHost(info.ServerName) && strings.EqualFold(info.ServerName, host)
		for _, proto := range info.SupportedProtos {
			if proto != "h2" && proto != "http/1.1" {
				ok = false
			}
		}
		return nil, io.EOF
	}})
	_ = server.Handshake()
	if !ok {
		return nil
	}
	return buf.Bytes()
}

func StartEgressProxy(ctx context.Context, client *http.Client, baseURL string) (string, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	transport := client.Transport
	if transport == nil {
		_ = ln.Close()
		return "", errors.New("missing private transport")
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 4096, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.RequestURI)
		if r.Method != "CONNECT" || err != nil || port != "443" || !validHost(host) || r.RequestURI != host+":443" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		var response io.ReadCloser
		defer func() {
			// Unblock the upload before HTTP/2 waits for it during response cleanup.
			_ = conn.Close()
			if response != nil {
				_ = response.Close()
			}
		}()
		defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
		req, err := http.NewRequestWithContext(ctx, "POST", baseURL+EgressPath, io.NopCloser(rw.Reader))
		if err != nil {
			return
		}
		req.Header.Set(targetHeader, r.RequestURI)
		resp, err := transport.RoundTrip(req)
		if err != nil {
			_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		response = resp.Body
		if resp.StatusCode != 200 {
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
			return
		}
		if _, err = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			_, _ = io.Copy(conn, resp.Body)
		}
	})}
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go func() { _ = srv.Serve(netutil.LimitListener(ln, sessionTunnels+1)) }()
	return "http://" + ln.Addr().String(), nil
}
