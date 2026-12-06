package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/pkg/client"
)

func TestRunSessionCreateImportsThenStartsClaude(t *testing.T) {
	var imported, started bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/workspaces/imports/claude":
			imported = true
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			if r.FormValue("scope") != "user" {
				t.Fatalf("scope=%q", r.FormValue("scope"))
			}
			if _, supplied := r.MultipartForm.Value["session_id"]; supplied {
				t.Fatal("session_id must be inferred from the transcript or its filename")
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"tpl_one","snapshot_id":"tpl_one","agent_type":"claude-acp","status":"ready","created_at":"2026-12-03T00:00:00Z"}`))
		case "/start":
			started = true
			var request client.StartRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			if request.WorkspaceID != "tpl_one" || request.Params == nil || request.Params.AgentType != "claude-acp" || request.Params.Pool != "preview" || request.Params.Message != "continue" {
				t.Fatalf("start request=%+v", request)
			}
			_, _ = w.Write([]byte(`{"session_id":"session-one"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "thread.jsonl")
	if err := os.WriteFile(path, []byte("{\"sessionId\":\"thread-one\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTAPI_KEY", "test-token")
	var output bytes.Buffer
	command := &cobra.Command{}
	command.SetOut(&output)
	err := runSessionCreate(command, &sessionCreateOptions{
		endpoint: server.URL, resumeJSONL: path, scope: "user", pool: "preview", message: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !imported || !started {
		t.Fatalf("imported=%v started=%v", imported, started)
	}
	var result map[string]string
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || result["session_id"] != "session-one" || result["workspace_id"] != "tpl_one" {
		t.Fatalf("output=%s err=%v", output.String(), err)
	}
}
