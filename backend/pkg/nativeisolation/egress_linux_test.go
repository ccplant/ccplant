package nativeisolation

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestEgress(t *testing.T) {
	if h, e := NewEgressHandler(nil); h != nil || e != nil {
		t.Fatal("default enabled")
	}
	for _, bad := range []string{"localhost", "127.0.0.1", "*.example.com", "foo.local", "foo.net:443", "a..net", "foo.net."} {
		if _, e := NewEgressHandler([]string{bad}); e == nil {
			t.Fatal(bad)
		}
	}
	for _, bad := range []string{"::1", "fc00::1", "2001:db8::1", "64:ff9b::1", "::ffff:127.0.0.1", "10.1.2.3", "100.64.0.1", "169.254.169.254", "192.0.2.1", "198.19.0.1", "240.0.0.1"} {
		if publicAddress(netip.MustParseAddr(bad).Unmap()) {
			t.Fatal(bad)
		}
	}
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer origin.Close()
	handler, err := NewEgressHandler([]string{"example.com", "mixed.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	h := handler.(*egressHandler)
	h.lookup = func(ctx context.Context, network, name string) ([]netip.Addr, error) {
		ips := []netip.Addr{netip.MustParseAddr("8.8.8.8")}
		if name == "mixed.example.com." {
			ips = append(ips, netip.MustParseAddr("::1"))
		} else if name != "example.com." {
			t.Error(name)
		}
		return ips, nil
	}
	var dials atomic.Int32
	h.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		if addr != "8.8.8.8:443" {
			t.Error(addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, origin.Listener.Addr().String())
	}
	manager := httptest.NewUnstartedServer(WithSessionLimit(h))
	manager.EnableHTTP2 = true
	manager.StartTLS()
	defer manager.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	endpoint, err := StartEgressProxy(ctx, manager.Client(), manager.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, _ := url.Parse(endpoint)
	tr := origin.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(proxy)
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for _, target := range []string{"mixed.example.com", "bad.example.com", "example.com:8443"} {
		resp, e := c.Get("https://" + target)
		if e == nil {
			_ = resp.Body.Close()
			t.Fatal(target)
		}
		if ne, ok := e.(net.Error); ok && ne.Timeout() {
			t.Fatal(e)
		}
	}
	wrong := tr.Clone()
	wrong.TLSClientConfig.ServerName = "other.example.com"
	defer wrong.CloseIdleConnections()
	if resp, e := (&http.Client{Transport: wrong, Timeout: 3 * time.Second}).Get("https://example.com"); e == nil {
		_ = resp.Body.Close()
		t.Fatal("accepted mismatched SNI")
	} else if ne, ok := e.(net.Error); ok && ne.Timeout() {
		t.Fatal(e)
	}
	if dials.Load() != 0 {
		t.Fatal("dial before matching SNI")
	}
	resp, err := c.Get("https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "ok" {
		t.Fatal(string(body), err)
	}
	cancel()
}

func TestEgressSessionLimit(t *testing.T) {
	if WithSessionLimit(nil) != nil {
		t.Fatal("enabled disabled handler")
	}
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	defer close(release)
	shared := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			entered <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusOK)
	})
	first, second := WithSessionLimit(shared), WithSessionLimit(shared)
	for range 8 {
		go first.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", EgressPath, nil))
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("early rejection")
		}
	}
	check := func(h http.Handler, want int) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", EgressPath, nil))
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
	}
	check(first, http.StatusServiceUnavailable)
	check(second, http.StatusOK)
}
