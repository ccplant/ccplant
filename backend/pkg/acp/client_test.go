package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionRuntimeInfoSnapshotsNegotiatedCapabilities(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initializeResult, err := os.ReadFile(filepath.Join("testdata", "initialize-response-claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	agentOut, toClient := io.Pipe()
	fromClient, agentIn := io.Pipe()
	c := NewClient(agentOut, agentIn, false)
	go func() { _ = c.Listen(ctx) }()

	agentErr := make(chan error, 1)
	go func() {
		decoder := json.NewDecoder(fromClient)
		for _, response := range []json.RawMessage{initializeResult, json.RawMessage(`{"sessionId":"session-1"}`)} {
			var req struct {
				ID json.RawMessage `json:"id"`
			}
			if err := decoder.Decode(&req); err != nil {
				agentErr <- err
				return
			}
			if _, err := fmt.Fprintf(toClient, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", req.ID, response); err != nil {
				agentErr <- err
				return
			}
		}
		agentErr <- nil
	}()

	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.NewSession(ctx, "/tmp", nil); err != nil {
		t.Fatal(err)
	}
	if err := <-agentErr; err != nil {
		t.Fatal(err)
	}

	first := c.SessionRuntimeInfo()
	if first.NegotiatedCapabilities == nil {
		t.Fatal("negotiated capability snapshot is missing")
	}
	caps := first.NegotiatedCapabilities.AgentCapabilities
	if !caps.LoadSession || caps.PromptCapabilities == nil || !caps.PromptCapabilities.EmbeddedContext {
		t.Fatalf("standard capabilities were not snapshotted: %+v", caps)
	}
	if !caps.SupportsExtension("providers") || caps.SessionCapabilities == nil || !caps.SessionCapabilities.Supports("fork") {
		t.Fatalf("extension capabilities were not snapshotted: %+v", caps)
	}

	first.NegotiatedCapabilities.AgentInfo.Name = "mutated"
	first.NegotiatedCapabilities.AgentCapabilities.Meta["authStatus"] = json.RawMessage(`{"mutated":true}`)
	second := c.SessionRuntimeInfo()
	if second.NegotiatedCapabilities.AgentInfo.Name == "mutated" {
		t.Fatal("session capability snapshot leaked a mutable AgentInfo pointer")
	}
	if string(second.NegotiatedCapabilities.AgentCapabilities.Meta["authStatus"]) == `{"mutated":true}` {
		t.Fatal("session capability snapshot leaked a mutable metadata map")
	}
}

func TestInitializeAdvertisesCompactionCapability(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	agentOut, toClient := io.Pipe()
	fromClient, agentIn := io.Pipe()
	c := NewClientWithAgentProfile(agentOut, agentIn, false, AgentProfileCodex)
	go func() { _ = c.Listen(ctx) }()

	agentErr := make(chan error, 1)
	go func() {
		var req struct {
			ID     json.RawMessage  `json:"id"`
			Method string           `json:"method"`
			Params InitializeParams `json:"params"`
		}
		if err := json.NewDecoder(fromClient).Decode(&req); err != nil {
			agentErr <- err
			return
		}
		if req.Method != "initialize" {
			agentErr <- fmt.Errorf("method=%s", req.Method)
			return
		}
		if req.Params.ProtocolVersion != ProtocolVersion {
			agentErr <- fmt.Errorf("protocolVersion=%d, want %d", req.Params.ProtocolVersion, ProtocolVersion)
			return
		}
		session := req.Params.ClientCapabilities.Session
		if session == nil || session.Compaction == nil {
			agentErr <- fmt.Errorf("compaction capability missing: %+v", req.Params.ClientCapabilities)
			return
		}
		_, _ = fmt.Fprintf(toClient, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}`+"\n", req.ID)
		agentErr <- nil
	}()

	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-agentErr; err != nil {
		t.Fatal(err)
	}
}

func TestHandleSessionUpdateRejectsForeignSessionOwner(t *testing.T) {
	c := NewClient(strings.NewReader(""), io.Discard, false)
	c.setSessionRuntimeInfo("owned", nil, nil)
	foreign, err := json.Marshal(SessionUpdateNotification{
		SessionId: "foreign",
		Update:    SessionUpdate{Kind: SessionUpdateKindToolCall, ToolCallId: "call"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.handleSessionUpdate(foreign)
	select {
	case update := <-c.Updates():
		t.Fatalf("received foreign update: %+v", update)
	default:
	}

	owned, err := json.Marshal(SessionUpdateNotification{
		SessionId: "owned",
		Update:    SessionUpdate{Kind: SessionUpdateKindToolCall, ToolCallId: "call"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.handleSessionUpdate(owned)
	select {
	case update := <-c.Updates():
		if update.ToolCallId != "call" {
			t.Fatalf("tool call id=%q, want call", update.ToolCallId)
		}
	default:
		t.Fatal("owned update was not delivered")
	}
}

func TestExtractModelFromConfigOptions(t *testing.T) {
	tests := []struct {
		name    string
		options []ConfigOption
		want    string
	}{
		{
			name: "string model default",
			options: []ConfigOption{
				{Key: "model", Default: "gpt-5.1-codex"},
			},
			want: "gpt-5.1-codex",
		},
		{
			name: "model id object default",
			options: []ConfigOption{
				{Key: "model", Default: map[string]interface{}{"id": "claude-sonnet-4.5"}},
			},
			want: "claude-sonnet-4.5",
		},
		{
			name: "description fallback",
			options: []ConfigOption{
				{Key: "provider_default", Description: "Current model", Default: "o4-mini"},
			},
			want: "o4-mini",
		},
		{
			name: "current value preferred over default",
			options: []ConfigOption{
				{Key: "model", CurrentValue: "gpt-5.1-codex", Default: "gpt-4.1"},
			},
			want: "gpt-5.1-codex",
		},
		{
			name: "v1 model category with id",
			options: []ConfigOption{
				{
					ID:           "model",
					Category:     "model",
					Type:         "select",
					CurrentValue: "gpt-5.1-codex",
					Options: []interface{}{
						map[string]interface{}{"value": "gpt-5.1-codex", "name": "GPT-5.1 Codex"},
					},
				},
			},
			want: "gpt-5.1-codex",
		},
		{
			name: "non model option ignored",
			options: []ConfigOption{
				{Key: "cwd", Default: "/workspace"},
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractModelFromConfigOptions(tt.options); got != tt.want {
				t.Fatalf("ExtractModelFromConfigOptions() = %q, want %q", got, tt.want)
			}
		})
	}
}
