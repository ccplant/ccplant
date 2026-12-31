package cmd

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

func startMetricsServer(ctx context.Context, port int, collectors ...prometheus.Collector) *http.Server {
	if port == 0 {
		return nil
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: metricsHandler(collectors...), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("Starting Prometheus metrics server on port %d", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("Prometheus metrics server failed: %v", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("Prometheus metrics server shutdown failed: %v", err)
		}
	}()
	return server
}

func metricsHandler(collectors ...prometheus.Collector) http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors...)
	metrics.RegisterResilience(registry)
	kvstore.RegisterReplicationMetrics(registry)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	return mux
}
