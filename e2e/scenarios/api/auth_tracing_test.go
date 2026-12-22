//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type authTraceSpan struct {
	Name         string
	SpanID       string
	ParentSpanID string
	Attributes   []struct {
		Key   string
		Value struct {
			IntValue string
		}
	}
}

func TestAuthTracing(t *testing.T) {
	apiURL := strings.TrimRight(os.Getenv("E2E_TARGET_API_URL"), "/")
	tempoURL := strings.TrimRight(os.Getenv("E2E_PARAM_TEMPO_URL"), "/")
	token := os.Getenv("E2E_AUTH_VALUE")
	if apiURL == "" || tempoURL == "" || token == "" || os.Getenv("E2E_AUTH_TYPE") != "bearer" {
		t.Fatal("preview API URL, Tempo query URL and GitHub bearer authentication are required")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	for _, authenticated := range []bool{true, false} {
		name := "api_token_miss"
		wantStatus := http.StatusUnauthorized
		if authenticated {
			name = "github"
			wantStatus = http.StatusNotFound
		}
		t.Run(name, func(t *testing.T) {
			traceID := strings.ReplaceAll(uuid.NewString(), "-", "")
			req, err := http.NewRequest(http.MethodPost, apiURL+"/"+uuid.NewString()+"/herdr/rpc", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("traceparent", "00-"+traceID+"-0123456789abcdef-01")
			if authenticated {
				req.Header.Set("Authorization", "Bearer "+token)
			} else {
				req.Header.Set("X-API-Key", "e2e-"+uuid.NewString())
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != wantStatus {
				t.Fatalf("HTTP status = %d, want %d", resp.StatusCode, wantStatus)
			}

			spans := waitForAuthTrace(t, client, tempoURL, traceID)
			middleware, ok := spans["auth.AuthMiddleware"]
			if !ok || middleware.ParentSpanID == "" {
				t.Fatalf("trace %s lacks an auth middleware child span", traceID)
			}
			providerName := "auth.APITokenRepository.GetBySecret"
			if authenticated {
				providerName = "auth.GitHubAuthProvider.Authenticate"
			}
			if span, ok := spans[providerName]; !ok || span.ParentSpanID != middleware.SpanID {
				t.Fatalf("trace %s lacks %s under auth middleware", traceID, providerName)
			}
			route, routed := spans["controllers.SessionController.RouteToSession"]
			if authenticated {
				if !routed || route.ParentSpanID != middleware.ParentSpanID {
					t.Fatalf("trace %s lacks a routing span alongside auth middleware", traceID)
				}
			} else {
				if routed {
					t.Fatalf("trace %s reached routing after rejection", traceID)
				}
				for _, attr := range middleware.Attributes {
					if attr.Key == "auth.rejection_status" && attr.Value.IntValue == "401" {
						return
					}
				}
				t.Fatalf("trace %s lacks the auth rejection status", traceID)
			}
		})
	}
}

func waitForAuthTrace(t *testing.T, client *http.Client, baseURL, traceID string) map[string]authTraceSpan {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/traces/"+traceID, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json")
		if token := os.Getenv("E2E_TEMPO_BEARER_TOKEN"); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		switch resp.StatusCode {
		case http.StatusOK:
			var trace struct {
				Batches []struct {
					ScopeSpans []struct {
						Spans []authTraceSpan
					}
				}
			}
			err := json.NewDecoder(resp.Body).Decode(&trace)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			spans := make(map[string]authTraceSpan)
			for _, batch := range trace.Batches {
				for _, scope := range batch.ScopeSpans {
					for _, span := range scope.Spans {
						spans[span.Name] = span
					}
				}
			}
			return spans
		case http.StatusNotFound:
			resp.Body.Close()
		default:
			resp.Body.Close()
			t.Fatalf("Tempo trace %s returned HTTP %d", traceID, resp.StatusCode)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("trace %s was not exported before timeout", traceID)
		case <-ticker.C:
		}
	}
}
