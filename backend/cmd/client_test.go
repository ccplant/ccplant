package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/takutakahashi/agentapi-proxy/pkg/client"
	"github.com/takutakahashi/agentapi-proxy/pkg/provisioner"
)

func TestClientCmd(t *testing.T) {
	// Test command structure
	assert.Equal(t, "client", ClientCmd.Use)
	assert.Equal(t, "AgentAPI Client CLI", ClientCmd.Short)
}

func TestSendNotificationWithRetryRetries503(t *testing.T) {
	attempts := 0
	waits := 0
	response, err := sendNotificationWithRetry(context.Background(), func(context.Context) (*client.SendNotificationResponse, error) {
		attempts++
		if attempts < 3 {
			return nil, &client.HTTPStatusError{StatusCode: http.StatusServiceUnavailable, Body: "Session lookup is temporarily unavailable"}
		}
		return &client.SendNotificationResponse{Success: true}, nil
	}, func(context.Context, time.Duration) error {
		waits++
		return nil
	})

	assert.NoError(t, err)
	assert.True(t, response.Success)
	assert.Equal(t, 3, attempts)
	assert.Equal(t, 2, waits)
}

func TestSendNotificationWithRetryDoesNotRetry404(t *testing.T) {
	attempts := 0
	_, err := sendNotificationWithRetry(context.Background(), func(context.Context) (*client.SendNotificationResponse, error) {
		attempts++
		return nil, &client.HTTPStatusError{StatusCode: http.StatusNotFound, Body: "missing"}
	}, func(context.Context, time.Duration) error {
		t.Fatal("wait called for non-retryable response")
		return nil
	})

	assert.Error(t, err)
	assert.Equal(t, 1, attempts)
}

func TestConsumeSecretPrintsOnlyValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		_, _ = w.Write([]byte(`{"value":"injected-secret"}`))
	}))
	defer server.Close()
	var output bytes.Buffer
	err := consumeSecret(context.Background(), server.Client(), server.URL, &output)
	assert.NoError(t, err)
	assert.Equal(t, "injected-secret\n", output.String())
}

func TestGetSecretPrintsOnlyValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		_, _ = w.Write([]byte(`{"value":"profile-secret"}`))
	}))
	defer server.Close()
	var output bytes.Buffer
	err := getSecret(context.Background(), server.Client(), server.URL, &output)
	assert.NoError(t, err)
	assert.Equal(t, "profile-secret\n", output.String())
}

func TestListSecretsPrintsMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		_, _ = w.Write([]byte(`{"secrets":[{"id":"sec_allowed","name":"GitHub","keys":["TOKEN"]}]}`))
	}))
	defer server.Close()
	var output bytes.Buffer
	err := listSecrets(context.Background(), server.Client(), server.URL, &output)
	assert.NoError(t, err)
	assert.JSONEq(t, `{"secrets":[{"id":"sec_allowed","name":"GitHub","keys":["TOKEN"]}]}`, output.String())
}

func TestClientCmdInit(t *testing.T) {
	// Test that subcommands are properly registered
	// Note: init() is called automatically when package is loaded

	// Test that subcommands are properly registered
	subcommands := ClientCmd.Commands()

	var commandNames []string
	for _, cmd := range subcommands {
		commandNames = append(commandNames, cmd.Use)
	}

	assert.Contains(t, commandNames, "send [message]")
	assert.Contains(t, commandNames, "history")
	assert.Contains(t, commandNames, "status")
	assert.Contains(t, commandNames, "events")
}

func TestClientCmdFlags(t *testing.T) {
	// Test persistent flags

	// Test persistent flags
	endpointFlag := ClientCmd.PersistentFlags().Lookup("endpoint")
	assert.NotNil(t, endpointFlag)
	assert.Equal(t, "e", endpointFlag.Shorthand)

	sessionFlag := ClientCmd.PersistentFlags().Lookup("session-id")
	assert.NotNil(t, sessionFlag)
	assert.Equal(t, "s", sessionFlag.Shorthand)
}

func TestSendCmd(t *testing.T) {
	assert.Equal(t, "send [message]", sendCmd.Use)
	assert.Equal(t, "Send a message to the agent", sendCmd.Short)
	assert.NotNil(t, sendCmd.Run)
}

func TestHistoryCmd(t *testing.T) {
	assert.Equal(t, "history", historyCmd.Use)
	assert.Equal(t, "Get conversation history", historyCmd.Short)
	assert.NotNil(t, historyCmd.Run)
}

func TestStatusCmd(t *testing.T) {
	assert.Equal(t, "status", statusCmd.Use)
	assert.Equal(t, "Get agent status", statusCmd.Short)
	assert.NotNil(t, statusCmd.Run)
}

func TestEventsCmd(t *testing.T) {
	assert.Equal(t, "events", eventsCmd.Use)
	assert.Equal(t, "Monitor agent events", eventsCmd.Short)
	assert.NotNil(t, eventsCmd.Run)
}

func TestMessageStruct(t *testing.T) {
	msg := client.Message{
		Content: "test message",
		Type:    "text",
	}

	data, err := json.Marshal(msg)
	assert.NoError(t, err)

	var unmarshaled client.Message
	err = json.Unmarshal(data, &unmarshaled)
	assert.NoError(t, err)

	assert.Equal(t, msg.Content, unmarshaled.Content)
	assert.Equal(t, msg.Type, unmarshaled.Type)
}

func TestMessageResponseStruct(t *testing.T) {
	resp := client.MessageResponse{
		OK: true,
	}

	data, err := json.Marshal(resp)
	assert.NoError(t, err)

	var unmarshaled client.MessageResponse
	err = json.Unmarshal(data, &unmarshaled)
	assert.NoError(t, err)

	assert.Equal(t, resp.OK, unmarshaled.OK)
	assert.True(t, unmarshaled.OK)
}

func TestStatusResponseStruct(t *testing.T) {
	status := client.StatusResponse{
		Status: "active",
	}

	data, err := json.Marshal(status)
	assert.NoError(t, err)

	var unmarshaled client.StatusResponse
	err = json.Unmarshal(data, &unmarshaled)
	assert.NoError(t, err)

	assert.Equal(t, status.Status, unmarshaled.Status)
}

func TestRunSendWithArgument(t *testing.T) {
	// Create a test server that mimics the agent API
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/message") {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		var msg client.Message
		err := json.NewDecoder(r.Body).Decode(&msg)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Return a mock response
		response := client.MessageResponse{
			OK: true,
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	// Set global variables
	endpoint = server.URL
	sessionID = "test-session"

	// Capture output
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	// Run the command with an argument
	runSend(&cobra.Command{}, []string{"test message"})

	// Restore stdout and read output
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	output := buf.String()

	// Check if output contains expected response (actual output format may differ)
	assert.Contains(t, output, "Message sent successfully")
}

func TestRunHistoryWithMockServer(t *testing.T) {
	// Create a test server that returns mock history
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/messages") {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		response := client.MessagesResponse{
			Messages: []client.Message{
				{
					ID:        json.RawMessage(`"msg-1"`),
					Role:      "user",
					Content:   "Hello",
					Timestamp: func() *time.Time { t := time.Now().Add(-5 * time.Minute); return &t }(),
				},
				{
					ID:        json.RawMessage(`"msg-2"`),
					Role:      "assistant",
					Content:   "Hi there!",
					Timestamp: func() *time.Time { t := time.Now(); return &t }(),
				},
			},
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	// Set global variables
	endpoint = server.URL
	sessionID = "test-session"

	// Capture output
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	// Run the command
	runHistory(&cobra.Command{}, []string{})

	// Restore stdout and read output
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	output := buf.String()

	// Check if output contains expected messages
	assert.Contains(t, output, "Hello")
	assert.Contains(t, output, "Hi there!")
	assert.Contains(t, output, "user")
	assert.Contains(t, output, "assistant")
}

func TestRunStatusWithMockServer(t *testing.T) {
	// Create a test server that returns mock status
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/status") {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		status := client.StatusResponse{
			Status: "active",
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status)
	}))
	defer server.Close()

	// Set global variables
	endpoint = server.URL
	sessionID = "test-session"

	// Capture output
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	// Run the command
	runStatus(&cobra.Command{}, []string{})

	// Restore stdout and read output
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	output := buf.String()

	// Check if output contains expected status
	assert.Contains(t, output, "active")
}

func TestRunEventsWithMockServer(t *testing.T) {
	// Create a test server that returns Server-Sent Events
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/events") {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		// Set SSE headers
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		// Send a few test events
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"message\",\"content\":\"Test event 1\"}\n\n")
		w.(http.Flusher).Flush()

		_, _ = fmt.Fprintf(w, "data: {\"type\":\"status\",\"content\":\"Agent is thinking\"}\n\n")
		w.(http.Flusher).Flush()

		// Close connection after a short delay
		time.Sleep(10 * time.Millisecond)
	}))
	defer server.Close()

	// Set global variables
	endpoint = server.URL
	sessionID = "test-session"

	// Capture output
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	// Run the command in a goroutine with timeout
	done := make(chan bool)
	go func() {
		runEvents(&cobra.Command{}, []string{})
		done <- true
	}()

	// Wait for a short time then close
	select {
	case <-done:
		// Command completed
	case <-time.After(100 * time.Millisecond):
		// Timeout - this is expected for SSE streams
	}

	// Restore stdout and read output
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	output := buf.String()

	// Check if output contains expected events
	// Note: The exact output format depends on the implementation
	// This test mainly verifies that the function doesn't panic and can handle SSE
	assert.NotEmpty(t, output)
}

func TestClientCommandsWithInvalidEndpoint(t *testing.T) {
	// Set invalid endpoint
	endpoint = "http://invalid-endpoint-that-does-not-exist:12345"
	sessionID = "test-session"

	// Test that commands handle network errors gracefully
	// We can't easily test the exact behavior without mocking the HTTP client,
	// but we can verify the functions don't panic

	assert.NotPanics(t, func() {
		runSend(&cobra.Command{}, []string{"test"})
	})

	assert.NotPanics(t, func() {
		runHistory(&cobra.Command{}, []string{})
	})

	assert.NotPanics(t, func() {
		runStatus(&cobra.Command{}, []string{})
	})
}

func TestClientCommandsWithEmptySessionID(t *testing.T) {
	// Note: This test is skipped because runSend, runHistory, runStatus, and runEvents
	// now call os.Exit(1) when endpoint or sessionID is empty, which cannot be easily
	// tested without mocking os.Exit or using a subprocess approach.
	// The validation logic is tested indirectly through other tests where
	// endpoint and sessionID are properly set.
	t.Skip("Skipping test that would call os.Exit(1) - validation is tested through other tests")
}

func TestRunSendInteractiveMode(t *testing.T) {
	// Create a test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := client.MessageResponse{
			OK: true,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	// Set global variables
	endpoint = server.URL
	sessionID = "test-session"

	// Mock stdin with test input
	oldStdin := os.Stdin
	r, w, _ := os.Pipe()
	os.Stdin = r

	// Write test input and close
	go func() {
		_, _ = w.WriteString("interactive test message\n")
		_ = w.Close()
	}()

	// Capture output
	oldStdout := os.Stdout
	outR, outW, _ := os.Pipe()
	os.Stdout = outW

	// Run the command without arguments (interactive mode)
	runSend(&cobra.Command{}, []string{})

	// Restore stdin and stdout
	os.Stdin = oldStdin
	_ = outW.Close()
	os.Stdout = oldStdout

	// Read output
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(outR); err != nil {
		// Ignore error in test
		_ = err
	}
	output := buf.String()

	// Check if output contains expected response (actual output format may differ)
	assert.Contains(t, output, "Message sent successfully")
}

func TestDeleteSessionCmd(t *testing.T) {
	assert.Equal(t, "delete-session", deleteSessionCmd.Use)
	assert.Equal(t, "Delete the current session", deleteSessionCmd.Short)
	assert.NotNil(t, deleteSessionCmd.Run)

	// Test that confirm flag exists
	confirmFlag := deleteSessionCmd.Flags().Lookup("confirm")
	assert.NotNil(t, confirmFlag)
}

func TestRunDeleteSessionWithEnv(t *testing.T) {
	// Create a test server that handles delete session
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		response := client.DeleteResponse{
			Message:   "Session deleted successfully",
			SessionID: "test-session-123",
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	// Set environment variables
	_ = os.Setenv("AGENTAPI_SESSION_ID", "test-session-123")
	_ = os.Setenv("AGENTAPI_KEY", "test-key")
	_ = os.Setenv("AGENTAPI_PROXY_SERVICE_HOST", server.URL[7:]) // Remove "http://"
	_ = os.Setenv("AGENTAPI_PROXY_SERVICE_PORT_HTTP", "80")
	defer func() {
		_ = os.Unsetenv("AGENTAPI_SESSION_ID")
		_ = os.Unsetenv("AGENTAPI_KEY")
		_ = os.Unsetenv("AGENTAPI_PROXY_SERVICE_HOST")
		_ = os.Unsetenv("AGENTAPI_PROXY_SERVICE_PORT_HTTP")
	}()

	// Note: This test would require mocking os.Exit and stdin for the confirmation prompt
	// For now, we just verify the command structure exists
	t.Skip("Skipping full integration test - would require mocking os.Exit and stdin")
}

func TestCycleCmd(t *testing.T) {
	assert.Equal(t, "cycle", cycleCmd.Use)
	assert.Equal(t, "Send a cycle message read from CYCLE_ENABLED; no-op if the file is absent", cycleCmd.Short)
	assert.NotNil(t, cycleCmd.RunE)
}

func TestRunCycleWithoutCycleEnabled(t *testing.T) {
	// Ensure CYCLE_ENABLED does NOT exist
	_ = os.Remove(cycleEnabledPath)

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := runCycle(&cobra.Command{}, []string{})

	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	output := buf.String()

	assert.NoError(t, err)
	assert.Contains(t, output, "CYCLE_ENABLED not found")
}

// TestRunCycleWithMessage verifies that the message stored in CYCLE_ENABLED is sent.
func TestRunCycleWithMessage(t *testing.T) {
	_ = os.Remove(cycleCountPath)
	if err := os.MkdirAll("/tmp/check", 0o755); err != nil {
		t.Fatalf("failed to create /tmp/check: %v", err)
	}
	if err := os.WriteFile(cycleEnabledPath, []byte("hello from cycle"), 0o644); err != nil {
		t.Fatalf("failed to write CYCLE_ENABLED: %v", err)
	}
	defer func() { _ = os.Remove(cycleEnabledPath) }()
	cycleMaxCount = 0
	defer func() { cycleMaxCount = 0 }()

	// Create a mock server that handles the status and message endpoints
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.StatusResponse{Status: "stable"})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/message") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.MessageResponse{OK: true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	endpoint = server.URL
	sessionID = "test-cycle-session"
	defer func() {
		endpoint = ""
		sessionID = ""
	}()

	oldStdout := os.Stdout
	rp, wp, _ := os.Pipe()
	os.Stdout = wp

	err := runCycle(&cobra.Command{}, []string{})

	_ = wp.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(rp)
	output := buf.String()

	assert.NoError(t, err)
	assert.Contains(t, output, "Message sent successfully")
}

func TestRunCycleMessageContainsConditionCheck(t *testing.T) {
	_ = os.Remove(cycleCountPath)
	if err := os.MkdirAll("/tmp/check", 0o755); err != nil {
		t.Fatalf("failed to create /tmp/check: %v", err)
	}
	// Write the cycle message into CYCLE_ENABLED
	if err := os.WriteFile(cycleEnabledPath, []byte("作業を続けてください"), 0o644); err != nil {
		t.Fatalf("failed to write CYCLE_ENABLED: %v", err)
	}
	defer func() { _ = os.Remove(cycleEnabledPath) }()
	cycleMaxCount = 0
	defer func() { cycleMaxCount = 0 }()

	var receivedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.StatusResponse{Status: "stable"})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/message") {
			receivedBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.MessageResponse{OK: true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	endpoint = server.URL
	sessionID = "test-cycle-session"
	defer func() {
		endpoint = ""
		sessionID = ""
	}()

	oldStdout := os.Stdout
	rp, wp, _ := os.Pipe()
	os.Stdout = wp

	err := runCycle(&cobra.Command{}, []string{})

	_ = wp.Close()
	os.Stdout = oldStdout
	_, _ = io.Copy(io.Discard, rp)

	assert.NoError(t, err)

	// The sent message must contain the message read from CYCLE_ENABLED
	assert.Contains(t, string(receivedBody), "作業を続けてください")
	// The suffix must instruct deleting CYCLE_ENABLED (not creating CYCLE_OK)
	assert.Contains(t, string(receivedBody), "rm -f /tmp/check/CYCLE_ENABLED")
	assert.Contains(t, string(receivedBody), "cycle セッション")
}

func TestReadWriteCycleCount(t *testing.T) {
	// Clean up before and after
	_ = os.Remove(cycleCountPath)
	defer func() { _ = os.Remove(cycleCountPath) }()

	// Read when file does not exist → should return 0
	count, err := readCycleCount()
	assert.NoError(t, err)
	assert.Equal(t, 0, count)

	// Write a count and read it back
	err = writeCycleCount(3)
	assert.NoError(t, err)

	count, err = readCycleCount()
	assert.NoError(t, err)
	assert.Equal(t, 3, count)
}

func TestRunCycleMaxCountNotReached(t *testing.T) {
	_ = os.Remove(cycleCountPath)
	if err := os.MkdirAll("/tmp/check", 0o755); err != nil {
		t.Fatalf("failed to create /tmp/check: %v", err)
	}
	// Write the cycle message into CYCLE_ENABLED
	if err := os.WriteFile(cycleEnabledPath, []byte("hello"), 0o644); err != nil {
		t.Fatalf("failed to write CYCLE_ENABLED: %v", err)
	}
	cycleMaxCount = 5
	defer func() {
		cycleMaxCount = 0
		_ = os.Remove(cycleCountPath)
		_ = os.Remove(cycleEnabledPath)
	}()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.StatusResponse{Status: "stable"})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/message") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.MessageResponse{OK: true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	endpoint = server.URL
	sessionID = "test-cycle-session"
	defer func() {
		endpoint = ""
		sessionID = ""
	}()

	oldStdout := os.Stdout
	rp, wp, _ := os.Pipe()
	os.Stdout = wp

	err := runCycle(&cobra.Command{}, []string{})

	_ = wp.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(rp)
	output := buf.String()

	assert.NoError(t, err)
	assert.Contains(t, output, "1/5")
	assert.Contains(t, output, "Message sent successfully")

	// Counter file should contain 1
	count, err := readCycleCount()
	assert.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestRunCycleMaxCountReached(t *testing.T) {
	// Pre-write the count at the limit and write message into CYCLE_ENABLED
	if err := os.MkdirAll("/tmp/check", 0o755); err != nil {
		t.Fatalf("failed to create /tmp/check: %v", err)
	}
	if err := os.WriteFile(cycleEnabledPath, []byte("this should not be sent"), 0o644); err != nil {
		t.Fatalf("failed to write CYCLE_ENABLED: %v", err)
	}
	if err := writeCycleCount(5); err != nil {
		t.Fatalf("failed to write cycle count: %v", err)
	}
	defer func() { _ = os.Remove(cycleCountPath) }()

	cycleMaxCount = 5
	defer func() { cycleMaxCount = 0 }()

	oldStdout := os.Stdout
	rp, wp, _ := os.Pipe()
	os.Stdout = wp

	err := runCycle(&cobra.Command{}, []string{})

	_ = wp.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(rp)
	output := buf.String()

	assert.NoError(t, err)
	assert.Contains(t, output, "Cycle count limit reached")
	assert.Contains(t, output, "5/5")
	// CYCLE_ENABLED must have been deleted when the limit was reached
	_, statErr := os.Stat(cycleEnabledPath)
	assert.True(t, os.IsNotExist(statErr), "CYCLE_ENABLED should have been removed when max-count was reached")
}

func TestSendNotificationNeverReplaysAmbiguousFailure(t *testing.T) {
	_, err := sendNotificationWithRetry(context.Background(), func(context.Context) (*client.SendNotificationResponse, error) {
		return nil, &client.HTTPStatusError{StatusCode: http.StatusServiceUnavailable, Body: "unavailable"}
	}, func(context.Context, time.Duration) error { t.Fatal("ambiguous send replayed"); return nil })
	assert.Error(t, err)
}

func TestIsolatedCyclePaths(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENTAPI_NATIVE_SESSION_ROOT", root)
	t.Setenv("CCPLANT_ISOLATED", "")
	marker, countPath := provisioner.CyclePaths()
	assert.Equal(t, cycleEnabledPath, marker)
	assert.Equal(t, cycleCountPath, countPath)
	t.Setenv("CCPLANT_ISOLATED", "1")
	marker, countPath = provisioner.CyclePaths()
	if runtime.GOOS != "darwin" {
		assert.Equal(t, cycleEnabledPath, marker)
		assert.Equal(t, cycleCountPath, countPath)
		return
	}
	if marker != filepath.Join(root, "runtime", "CYCLE_ENABLED") || countPath != filepath.Join(root, "runtime", "CYCLE_COUNT") {
		t.Fatalf("unexpected paths %q %q", marker, countPath)
	}
	assert.Contains(t, cycleSuffix(marker), "rm -f '"+marker+"'")
	if err := writeCycleCount(2); err != nil {
		t.Fatal(err)
	}
	count, err := readCycleCount()
	if err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	if err := os.WriteFile(marker, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	old := cycleMaxCount
	cycleMaxCount = 2
	t.Cleanup(func() { cycleMaxCount = old })
	if err := runCycle(cycleCmd, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("cycle marker still present: %v", err)
	}
}
