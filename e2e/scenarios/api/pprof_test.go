//go:build e2e

package api_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPprofInternalOnly(t *testing.T) {
	const heapPath = "/debug/pprof/heap"
	local := os.Getenv("E2E_PARAM_PPROF_URL")
	localURL, err := url.Parse(local)
	if err != nil || localURL.Scheme != "http" || localURL.Hostname() != "127.0.0.1" {
		t.Fatal("E2E_PARAM_PPROF_URL must be an HTTP URL on 127.0.0.1")
	}
	publicAPI := os.Getenv("E2E_TARGET_API_URL")
	if publicAPI == "" {
		t.Fatal("E2E_TARGET_API_URL is required")
	}
	backendIP, err := netip.ParseAddr(os.Getenv("E2E_PARAM_BACKEND_IP"))
	if err != nil || !backendIP.IsGlobalUnicast() {
		t.Fatal("E2E_PARAM_BACKEND_IP must be the backend's non-loopback IP")
	}

	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	publicAPI = strings.TrimRight(publicAPI, "/")
	health, err := http.NewRequestWithContext(t.Context(), http.MethodGet, publicAPI+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(health)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API health check returned HTTP %d", resp.StatusCode)
	}

	check := func(target, host string, profileExpected bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		isProfile := resp.Header.Get("Content-Disposition") == `attachment; filename="heap"`
		if profileExpected && (resp.StatusCode != http.StatusOK || !isProfile) {
			t.Fatalf("%s: want heap profile, got HTTP %d (profile: %t)", target, resp.StatusCode, isProfile)
		}
		if !profileExpected && (isProfile || resp.StatusCode < 300 || resp.StatusCode >= 500) {
			t.Fatalf("%s: want a non-profile rejection or redirect, got HTTP %d (profile: %t)", target, resp.StatusCode, isProfile)
		}
	}

	check(strings.TrimRight(local, "/")+heapPath, "", true)
	check(strings.TrimRight(local, "/")+heapPath, "external.example", false)
	check(publicAPI+heapPath, "", false)
	if frontend := strings.TrimRight(os.Getenv("E2E_TARGET_FRONTEND_URL"), "/"); frontend != "" {
		for _, prefix := range []string{"", "/api/v1", "/api/proxy"} {
			check(frontend+prefix+heapPath, "", false)
		}
	}

	address := net.JoinHostPort(backendIP.String(), "6060")
	if os.Getenv("E2E_PARAM_EXPECT_POD_PPROF") == "true" {
		check("http://"+address+heapPath, "", true)
		check("http://"+address+heapPath, "external.example", false)
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err == nil {
		conn.Close()
		t.Fatalf("pprof port accepted a connection on %s", address)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("%s: expected connection refused, got %v", address, err)
	}
}
