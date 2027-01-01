// Package heartbeat records manager heartbeat and runner poll outcomes.
package heartbeat

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/otel/trace"
)

const (
	SnapshotHeader  = "X-Manager-Allocation-Snapshot"
	ReadyHeader     = "X-Manager-Allocation-Ready"
	RequestIDHeader = "X-Heartbeat-Request-ID"
	Manager         = "manager"
	RunnerPoll      = "runner_poll"
	RuntimePoll     = "runtime_poll"
)

// RequestID accepts only UUIDs so arbitrary header values cannot enter logs.
func RequestID(req *http.Request) string {
	id, err := uuid.Parse(req.Header.Get(RequestIDHeader))
	if err != nil {
		return ""
	}
	return id.String()
}

// Observer belongs to a single heartbeat or runner polling loop.
type Observer struct {
	lastSuccess time.Time
	failures    int
}

func (o *Observer) Send(ctx context.Context, client *http.Client, req *http.Request, requestErr error, kind, id string, started time.Time, result any) (int, error) {
	sendStarted := time.Now()
	requestID := uuid.NewString()
	stage, status := "build_request", 0
	var traceID string
	var receiverAcknowledged bool
	err := requestErr
	if err == nil {
		err = telemetry.OperationErr(ctx, "heartbeat."+kind, func(ctx context.Context) error {
			traceID = trace.SpanContextFromContext(ctx).TraceID().String()
			req = req.WithContext(trace.ContextWithSpan(req.Context(), trace.SpanFromContext(ctx)))
			req.Header.Set(RequestIDHeader, requestID)
			telemetry.InjectHTTP(ctx, req)
			stage = "transport"
			resp, err := client.Do(req)
			if err != nil {
				var timeout net.Error
				var dns *net.DNSError
				var certificate *tls.CertificateVerificationError
				var authority x509.UnknownAuthorityError
				var network *net.OpError
				switch {
				case errors.As(err, &dns):
					stage = "dns"
				case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()):
					stage = "timeout"
				case errors.As(err, &certificate) || errors.As(err, &authority):
					stage = "tls_certificate"
				case errors.As(err, &network) && network.Op == "dial":
					stage = "connect"
				}
				return errors.New(stage)
			}
			defer func() { _ = resp.Body.Close() }()
			status = resp.StatusCode
			receiverAcknowledged = resp.Header.Get(RequestIDHeader) == requestID
			telemetry.SetAttributes(ctx, telemetry.Int64("http.response.status_code", int64(status)))
			stage = "http_response"
			if status/100 != 2 || (kind != Manager && status != http.StatusOK && status != http.StatusNoContent) {
				return fmt.Errorf("HTTP %d", status)
			}
			if kind != Manager && status == http.StatusNoContent {
				return nil
			}
			stage = "decode_response"
			if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
				return errors.New("invalid heartbeat response")
			}
			return nil
		}, telemetry.String("heartbeat.request_id", requestID), telemetry.String("heartbeat.target_id", id))
	}

	if ctx.Err() != nil {
		return status, ctx.Err()
	}
	now := time.Now()
	attrs := []any{"kind", kind, "target_id", id, "heartbeat_id", requestID, "http_status", status, "duration_ms", now.Sub(started).Milliseconds(), "trace_id", traceID,
		"receiver_acknowledged", receiverAcknowledged, "prepare_ms", sendStarted.Sub(started).Milliseconds()}
	if !o.lastSuccess.IsZero() {
		attrs = append(attrs, "last_success_at", o.lastSuccess.UTC(), "gap_ms", now.Sub(o.lastSuccess).Milliseconds())
	}
	if err != nil {
		o.failures++
		slog.Warn("heartbeat send failed", append(attrs, "stage", stage, "consecutive_failures", o.failures)...)
		return status, fmt.Errorf("heartbeat request failed at %s (HTTP %d)", stage, status)
	}
	switch {
	case o.lastSuccess.IsZero() || o.failures > 0:
		slog.Info("heartbeat accepted", append(attrs, "previous_failures", o.failures)...)
	case now.Sub(o.lastSuccess) >= time.Minute:
		slog.Warn("heartbeat accepted after a gap", attrs...)
	}
	o.lastSuccess, o.failures = now, 0
	return status, nil
}

// ManagerBackoff belongs to one heartbeat loop. Keep probing for re-enablement
// without restarting the manager or interrupting existing sessions.
type ManagerBackoff struct {
	delay time.Duration
	next  time.Time
}

func (b *ManagerBackoff) Ready(now time.Time) bool { return !now.Before(b.next) }

func (b *ManagerBackoff) Observe(status int, now time.Time) {
	if status != http.StatusUnauthorized {
		*b = ManagerBackoff{}
		return
	}
	b.delay = min(5*time.Minute, max(time.Minute, 2*b.delay))
	b.next = now.Add(b.delay)
}
