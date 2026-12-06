package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClientSendNotificationPreservesHTTPStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	_, err := NewClient(server.URL).SendNotification(context.Background(), &SendNotificationRequest{Title: "done", Body: "done", SessionID: "session"})
	var statusErr *HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	require.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
}

func TestNewClient(t *testing.T) {
	baseURL := "http://localhost:8080"
	client := NewClient(baseURL)

	if client == nil {
		t.Fatal("NewClient returned nil")
	}

	if client.baseURL != baseURL {
		t.Errorf("Expected baseURL %s, got %s", baseURL, client.baseURL)
	}

	if client.httpClient == nil {
		t.Fatal("httpClient is nil")
	}

	// Verify it's the default HTTP client by checking if it's an *http.Client
	if _, ok := client.httpClient.(*http.Client); !ok {
		t.Error("Expected httpClient to be *http.Client")
	}
}

func TestClient_Start(t *testing.T) {
	tests := []struct {
		name           string
		request        *StartRequest
		serverResponse string
		serverStatus   int
		wantErr        bool
		expectedID     string
	}{
		{
			name: "successful start",
			request: &StartRequest{
				Environment: map[string]string{"TEST": "value"},
			},
			serverResponse: `{"session_id": "test-session-123"}`,
			serverStatus:   http.StatusOK,
			wantErr:        false,
			expectedID:     "test-session-123",
		},
		{
			name:           "server error",
			request:        &StartRequest{},
			serverResponse: `{"error": "internal server error"}`,
			serverStatus:   http.StatusInternalServerError,
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/start" {
					t.Errorf("Expected POST /start, got %s %s", r.Method, r.URL.Path)
				}

				var req StartRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("Failed to decode request: %v", err)
				}

				// UserID field removed from StartRequest

				w.WriteHeader(tt.serverStatus)
				if _, err := w.Write([]byte(tt.serverResponse)); err != nil {
					t.Errorf("Failed to write response: %v", err)
				}
			}))
			defer server.Close()

			client := NewClient(server.URL)
			resp, err := client.Start(context.Background(), tt.request)

			if tt.wantErr {
				if err == nil {
					t.Error("Expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			if resp.SessionID != tt.expectedID {
				t.Errorf("Expected session ID %s, got %s", tt.expectedID, resp.SessionID)
			}
		})
	}
}

func TestClientImportClaudeWorkspace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/workspaces/imports/claude" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		if r.FormValue("name") != "Imported" || r.FormValue("scope") != "team" || r.FormValue("team_id") != "org/team" {
			t.Fatalf("unexpected form: %#v", r.MultipartForm.Value)
		}
		if _, supplied := r.MultipartForm.Value["session_id"]; supplied {
			t.Fatal("session_id must not be sent separately from the transcript")
		}
		file, _, err := r.FormFile("transcript")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != "{\"sessionId\":\"thread-1\"}\n" {
			t.Fatalf("transcript=%q err=%v", data, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"tpl_imported","snapshot_id":"tpl_imported","name":"Imported","scope":"team","team_id":"org/team","agent_type":"claude-acp","status":"ready","created_at":"2026-12-03T00:00:00Z"}`))
	}))
	defer server.Close()

	workspace, err := NewClient(server.URL).ImportClaudeWorkspace(context.Background(), strings.NewReader("{\"sessionId\":\"thread-1\"}\n"), "thread-1.jsonl", ImportClaudeWorkspaceRequest{Name: "Imported", Scope: "team", TeamID: "org/team"})
	if err != nil {
		t.Fatal(err)
	}
	if workspace.ID != "tpl_imported" || workspace.AgentType != "claude-acp" {
		t.Fatalf("workspace=%+v", workspace)
	}
}

func TestClient_DryRunStart(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/start" || r.URL.Query().Get("dry_run") != "true" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dry_run":true,"session_id":"candidate","decision":"create","placement":{"pool":"linux"},"redactions":["/settings/env/TOKEN"]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	response, err := client.DryRunStart(context.Background(), &StartRequest{Scope: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !response.DryRun || response.SessionID != "candidate" || response.Decision != "create" || response.Placement["pool"] != "linux" {
		t.Fatalf("unexpected response: %#v", response)
	}
}

func TestClient_Search(t *testing.T) {
	tests := []struct {
		name           string
		status         string
		serverResponse string
		serverStatus   int
		wantErr        bool
		expectedCount  int
	}{
		{
			name:           "successful search",
			status:         "active",
			serverResponse: `{"sessions": [{"session_id": "session1", "user_id": "test-user", "status": "active", "started_at": "2023-01-01T00:00:00Z", "port": 9000}]}`,
			serverStatus:   http.StatusOK,
			wantErr:        false,
			expectedCount:  1,
		},
		{
			name:           "empty result",
			status:         "",
			serverResponse: `{"sessions": []}`,
			serverStatus:   http.StatusOK,
			wantErr:        false,
			expectedCount:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/search" {
					t.Errorf("Expected GET /search, got %s %s", r.Method, r.URL.Path)
				}

				status := r.URL.Query().Get("status")

				if status != tt.status {
					t.Errorf("Expected status %s, got %s", tt.status, status)
				}

				w.WriteHeader(tt.serverStatus)
				if _, err := w.Write([]byte(tt.serverResponse)); err != nil {
					t.Errorf("Failed to write response: %v", err)
				}
			}))
			defer server.Close()

			client := NewClient(server.URL)
			resp, err := client.Search(context.Background(), tt.status)

			if tt.wantErr {
				if err == nil {
					t.Error("Expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			if len(resp.Sessions) != tt.expectedCount {
				t.Errorf("Expected %d sessions, got %d", tt.expectedCount, len(resp.Sessions))
			}
		})
	}
}

func TestClient_SendMessage(t *testing.T) {
	tests := []struct {
		name           string
		sessionID      string
		message        *Message
		serverResponse string
		serverStatus   int
		wantErr        bool
	}{
		{
			name:      "successful message send",
			sessionID: "test-session",
			message: &Message{
				Content: "Hello, agent!",
				Type:    "user",
			},
			serverResponse: `{"ok": true}`,
			serverStatus:   http.StatusOK,
			wantErr:        false,
		},
		{
			name:      "session not found",
			sessionID: "nonexistent",
			message: &Message{
				Content: "Hello",
				Type:    "user",
			},
			serverResponse: `{"error": "Session not found"}`,
			serverStatus:   http.StatusNotFound,
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedPath := "/" + tt.sessionID + "/message"
				if r.Method != "POST" || r.URL.Path != expectedPath {
					t.Errorf("Expected POST %s, got %s %s", expectedPath, r.Method, r.URL.Path)
				}

				var msg Message
				if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
					t.Errorf("Failed to decode message: %v", err)
				}

				if msg.Content != tt.message.Content {
					t.Errorf("Expected content %s, got %s", tt.message.Content, msg.Content)
				}

				w.WriteHeader(tt.serverStatus)
				if _, err := w.Write([]byte(tt.serverResponse)); err != nil {
					t.Errorf("Failed to write response: %v", err)
				}
			}))
			defer server.Close()

			client := NewClient(server.URL)
			resp, err := client.SendMessage(context.Background(), tt.sessionID, tt.message)

			if tt.wantErr {
				if err == nil {
					t.Error("Expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			if !resp.OK {
				t.Error("Expected OK to be true, got false")
			}
		})
	}
}

func TestClient_GetMessages(t *testing.T) {
	sessionID := "test-session"
	serverResponse := `{"messages": [{"content": "Hello", "type": "user", "role": "user", "timestamp": "2023-01-01T00:00:00Z", "id": "msg1"}]}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedPath := "/" + sessionID + "/messages"
		if r.Method != "GET" || r.URL.Path != expectedPath {
			t.Errorf("Expected GET %s, got %s %s", expectedPath, r.Method, r.URL.Path)
		}

		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(serverResponse)); err != nil {
			t.Errorf("Failed to write response: %v", err)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	resp, err := client.GetMessages(context.Background(), sessionID)

	if err != nil {
		t.Errorf("Unexpected error: %v", err)
		return
	}

	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
		return
	}

	if resp.Messages[0].Content != "Hello" {
		t.Errorf("Expected content 'Hello', got %s", resp.Messages[0].Content)
	}
}

func TestClient_GetStatus(t *testing.T) {
	sessionID := "test-session"
	serverResponse := `{"status": "stable"}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedPath := "/" + sessionID + "/status"
		if r.Method != "GET" || r.URL.Path != expectedPath {
			t.Errorf("Expected GET %s, got %s %s", expectedPath, r.Method, r.URL.Path)
		}

		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(serverResponse)); err != nil {
			t.Errorf("Failed to write response: %v", err)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	resp, err := client.GetStatus(context.Background(), sessionID)

	if err != nil {
		t.Errorf("Unexpected error: %v", err)
		return
	}

	if resp.Status != "stable" {
		t.Errorf("Expected status 'stable', got %s", resp.Status)
	}
}

func TestClient_StreamEvents(t *testing.T) {
	sessionID := "test-session"
	testEvents := []string{
		"data: {\"type\": \"message\", \"content\": \"Hello\"}",
		"data: {\"type\": \"status\", \"status\": \"running\"}",
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedPath := "/" + sessionID + "/events"
		if r.Method != "GET" || r.URL.Path != expectedPath {
			t.Errorf("Expected GET %s, got %s %s", expectedPath, r.Method, r.URL.Path)
		}

		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Expected Accept: text/event-stream, got %s", r.Header.Get("Accept"))
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)

		for _, event := range testEvents {
			if _, err := w.Write([]byte(event + "\n")); err != nil {
				t.Errorf("Failed to write event: %v", err)
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	eventChan, errorChan := client.StreamEvents(ctx, sessionID)

	var receivedEvents []string
	for {
		select {
		case event, ok := <-eventChan:
			if !ok {
				goto end
			}
			receivedEvents = append(receivedEvents, event)
		case err := <-errorChan:
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}
		case <-time.After(2 * time.Second):
			goto end
		}
	}

end:
	if len(receivedEvents) != len(testEvents) {
		t.Errorf("Expected %d events, got %d", len(testEvents), len(receivedEvents))
		return
	}

	for i, expected := range testEvents {
		if !strings.Contains(receivedEvents[i], expected) {
			t.Errorf("Event %d: expected to contain %s, got %s", i, expected, receivedEvents[i])
		}
	}
}
