package cmd

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"time"
)

const pprofPort = 6060

func startPprofServer(ctx context.Context, apiPort string, metricsPort int) {
	apiPortNumber, _ := net.LookupPort("tcp", apiPort)
	if apiPortNumber == pprofPort || metricsPort == pprofPort {
		log.Printf("pprof disabled: port %d is configured for the API or metrics", pprofPort)
		return
	}

	const host = "127.0.0.1"
	// Use a private mux. API and metrics servers also use explicit handlers,
	// so net/http/pprof's registrations on DefaultServeMux are never served.
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+host+"/debug/pprof/", pprof.Index)
	mux.HandleFunc("GET "+host+"/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET "+host+"/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET "+host+"/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET "+host+"/debug/pprof/trace", pprof.Trace)

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: pprofPort})
	if err != nil {
		log.Printf("pprof listener failed: %v", err)
		return
	}
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		if err := server.Close(); err != nil {
			log.Printf("pprof shutdown failed: %v", err)
		}
	}()
	go func() {
		log.Printf("Starting pprof on %s", listener.Addr())
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("pprof server failed: %v", err)
		}
	}()
}
