package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestACPTextPromptUsesBridgeIDForPromptAndCancel(t *testing.T) {
	steps := []struct {
		path, method, bridgeID string
	}{
		{"/source/session", "", "source-acp"},
		{"/source/rpc", "session/prompt", "source-acp"},
		{"/restored/session", "", "restored-acp"},
		{"/restored/rpc", "session/prompt", "restored-acp"},
		{"/source/rpc", "session/cancel", "source-acp"},
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) || r.URL.Path != steps[i].path {
			t.Errorf("unexpected request %d: %s", i, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step := steps[i]
		if step.method == "" {
			if r.Method != http.MethodGet {
				t.Errorf("session lookup used %s", r.Method)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": step.bridgeID})
			return
		}
		var rpc struct {
			Method string `json:"method"`
			ID     *int64 `json:"id"`
			Params struct {
				ID     string                        `json:"sessionId"`
				Prompt []struct{ Type, Text string } `json:"prompt"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil || r.Method != http.MethodPost || rpc.Method != step.method || rpc.Params.ID != step.bridgeID {
			t.Errorf("invalid %s request at step %d", step.method, i)
		}
		if step.method == "session/prompt" {
			parts := rpc.Params.Prompt
			if rpc.ID == nil || *rpc.ID != 42 || len(parts) != 1 || parts[0].Type != "text" || parts[0].Text != "/compact" {
				t.Error("prompt ID or text changed")
			}
			w.WriteHeader(http.StatusAccepted)
		} else if rpc.ID != nil {
			t.Error("cancel must be a notification")
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	source, err := c.SendACPTextPrompt(t.Context(), "source", 42, "/compact")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendACPTextPrompt(t.Context(), "restored", 42, "/compact"); err != nil {
		t.Fatal(err)
	}
	if err := source.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	if int(calls.Load()) != len(steps) {
		t.Fatal("missing ACP request")
	}
}

func TestACPTextPromptRejectsInvalidBridgeAndRPCError(t *testing.T) {
	for _, tc := range []struct {
		name, session, want string
	}{
		{"missing", `{}`, "sessionId"},
		{"blank", `{"sessionId":"  "}`, "sessionId"},
		{"rpc error", `{"sessionId":"bridge"}`, "-32602"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/public/session" {
					_, _ = fmt.Fprint(w, tc.session)
					return
				}
				if tc.want == "sessionId" {
					t.Error("sent prompt without a valid bridge ID")
				}
				_, _ = fmt.Fprint(w, `{"error":{"code":-32602,"message":"private details"}}`)
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
			p, err := c.SendACPTextPrompt(t.Context(), "public", 42, "hello")
			if p != nil || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private details") {
				t.Error("expected sanitized rejection")
			}
		})
	}
}
