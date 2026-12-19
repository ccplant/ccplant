package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAIRFileChangeReportWorkspaceAndOwnership(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "outside")))
	client := &Client{
		sessionId: "owner", workspaceRoot: workspace,
		clientCapabilities: ClientCapabilitiesForAgent(AgentProfileCodex),
		negotiated: NegotiatedCapabilities{Meta: map[string]json.RawMessage{
			"jetbrains": json.RawMessage(`{"air":{"version":1,"capabilities":["agentFileChangeReport"]}}`),
		}},
	}

	params := PromptParams{SessionId: "owner"}
	defer client.requestFileChanges(&params)()
	require.NotEmpty(t, params.Meta)
	var requestID string
	for id := range client.fileChangeRequests {
		requestID = id
	}

	metadata, err := json.Marshal(map[string]any{"jetbrains": map[string]any{"air": map[string]any{
		"version": 1, "agentFileChangeReport": FileChangeReport{
			Version: 1, RequestID: requestID, Status: "reported", DeclaredComplete: true,
			Paths: []string{
				filepath.Join(workspace, "deleted.go"),
				filepath.Join(workspace, "deleted.go"),
				filepath.Join(outside, "outside.go"),
				filepath.Join(workspace, "outside", "missing.go"),
			},
		},
	}}})
	require.NoError(t, err)

	foreign := SessionUpdate{SourceSessionId: "other", Meta: metadata}
	client.consumeFileChangeReport(&foreign)
	require.Nil(t, foreign.FileChanges)
	require.NotContains(t, string(foreign.Meta), fileChangeReportCapability)

	owned := SessionUpdate{SourceSessionId: "owner", Meta: metadata}
	client.consumeFileChangeReport(&owned)
	require.NotNil(t, owned.FileChanges)
	require.Equal(t, []string{"deleted.go"}, owned.FileChanges.Paths)
	require.True(t, owned.FileChanges.Truncated)
	require.False(t, owned.FileChanges.DeclaredComplete)
	require.NotContains(t, string(owned.Meta), fileChangeReportCapability)

	replay := SessionUpdate{SourceSessionId: "owner", Meta: metadata}
	client.consumeFileChangeReport(&replay)
	require.Nil(t, replay.FileChanges)

	client.clientCapabilities = ClientCapabilitiesForAgent(AgentProfilePi)
	params.Meta = nil
	defer client.requestFileChanges(&params)()
	require.Nil(t, params.Meta)
}

func TestAIRKnownModelsRefreshOnLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	agentOut, toClient := io.Pipe()
	fromClient, agentIn := io.Pipe()
	defer toClient.Close()
	defer agentIn.Close()
	client := NewClientWithAgentProfile(agentOut, agentIn, false, AgentProfileClaude)
	go func() { _ = client.Listen(ctx) }()

	responses := []struct {
		method string
		result string
	}{
		{"initialize", `{"protocolVersion":1,"agentCapabilities":{"loadSession":true},"_meta":{"jetbrains":{"air":{"version":1,"capabilities":["knownModels","modelList"]}}}}`},
		{"session/new", `{"sessionId":"new","configOptions":[{"id":"model","category":"model","currentValue":"m"}]}`},
		{"_providers/models", `{"knownModels":[{"id":"m","name":"Original Model"}]}`},
		{"session/load", `{"configOptions":[{"id":"model","category":"model","currentValue":"custom"}]}`},
		{"_providers/models", `{"knownModels":[{"id":"m","name":"New Model Name"}]}`},
	}
	agentErr := make(chan error, 1)
	go func() {
		decoder := json.NewDecoder(fromClient)
		for _, response := range responses {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := decoder.Decode(&req); err != nil {
				agentErr <- err
				return
			}
			if req.Method != response.method {
				agentErr <- fmt.Errorf("method %s, want %s", req.Method, response.method)
				return
			}
			if _, err := fmt.Fprintf(toClient, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", req.ID, response.result); err != nil {
				agentErr <- err
				return
			}
		}
		agentErr <- nil
	}()

	workspace := t.TempDir()
	require.NoError(t, client.Initialize(ctx))
	require.NoError(t, client.NewSession(ctx, workspace, nil))
	require.Equal(t, "m", client.SessionRuntimeInfo().Model)
	require.Equal(t, []KnownModel{{ID: "m", Name: "Original Model"}}, client.SessionRuntimeInfo().KnownModels)
	require.NoError(t, client.LoadSession(ctx, "resumed", workspace, nil))
	require.NoError(t, <-agentErr)
	require.Equal(t, "custom", client.SessionRuntimeInfo().Model)
	require.Equal(t, []KnownModel{{ID: "m", Name: "New Model Name"}}, client.SessionRuntimeInfo().KnownModels)
}
