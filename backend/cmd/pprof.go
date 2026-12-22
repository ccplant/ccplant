package cmd

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"os"
	"slices"
	"time"
)

const pprofPort = 6060

func startPprofServer(ctx context.Context, apiPort string, metricsPort int) {
	apiPortNumber, _ := net.LookupPort("tcp", apiPort)
	if apiPortNumber == pprofPort || metricsPort == pprofPort {
		log.Printf("pprof disabled: port %d is configured for the API or metrics", pprofPort)
		return
	}

	addresses := []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1})}
	if raw := os.Getenv("AGENTAPI_PPROF_POD_IP"); raw != "" {
		ip, err := netip.ParseAddr(raw)
		if err != nil || ip.Zone() != "" || !ip.IsPrivate() {
			log.Print("pprof Pod listener disabled: expected a private Pod IP")
		} else {
			addresses = append(addresses, ip.Unmap())
		}
	}

	// Use a private mux. API and metrics servers also use explicit handlers,
	// so net/http/pprof's registrations on DefaultServeMux are never served.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = r.Host
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !slices.Contains(addresses, ip.Unmap()) {
				http.NotFound(w, r)
				return
			}
			mux.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		if err := server.Close(); err != nil {
			log.Printf("pprof shutdown failed: %v", err)
		}
	}()
	for _, ip := range addresses {
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, pprofPort)))
		if err != nil {
			log.Printf("pprof listener failed: %v", err)
			continue
		}
		go func() {
			log.Printf("Starting pprof on %s", listener.Addr())
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("pprof server failed: %v", err)
			}
		}()
	}
}
