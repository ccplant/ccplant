package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunHerdrNotificationBridgeSendsACPPrompt(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "")
	var rpcBody map[string]interface{}
	socketPath := filepath.Join(t.TempDir(), "agent.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "acp-session"})
		case http.MethodPost + " /rpc":
			if err := json.NewDecoder(r.Body).Decode(&rpcBody); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	var output bytes.Buffer
	if err := RunHerdrNotificationBridge(context.Background(), bytes.NewBufferString("<hc>child exited</hc>\n"), &output, "codex-acp", socketPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "state=working:app=ccplant-hc-bridge") {
		t.Fatalf("bridge status missing from %q", output.String())
	}
	if rpcBody["method"] != "session/prompt" {
		t.Fatalf("RPC method = %v, want session/prompt", rpcBody["method"])
	}
	params := rpcBody["params"].(map[string]interface{})
	if params["sessionId"] != "acp-session" {
		t.Fatalf("session ID = %v, want acp-session", params["sessionId"])
	}
	prompt := params["prompt"].([]interface{})[0].(map[string]interface{})
	if prompt["text"] != "<hc>child exited</hc>" {
		t.Fatalf("prompt text = %v", prompt["text"])
	}
}

func TestRunHerdrNotificationBridgeForwardsUnreportedChildCompletion(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "waited")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("HC_TERMINAL_ID", "t1")
	t.Setenv("HC_TEST_MARKER", marker)
	writeFakeHC(t, dir, `
if [ ! -e "$HC_TEST_MARKER" ]; then
  : > "$HC_TEST_MARKER"
  printf '%s\n' '{"children":[{"ended":true,"status":"done","terminal":"t7","turn":3}],"ended":true,"reason":"children","terminal":"t1","turn":0}'
  exit 0
fi
sleep 30
`)

	socketPath := filepath.Join(dir, "agent.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	prompts := make(chan string, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /session":
			_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": "acp-session"})
		case http.MethodPost + " /rpc":
			var body struct {
				Params struct {
					Prompt []struct {
						Text string `json:"text"`
					} `json:"prompt"`
				} `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			prompts <- body.Params.Prompt[0].Text
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- RunHerdrNotificationBridge(context.Background(), reader, io.Discard, "codex-acp", socketPath)
	}()

	select {
	case prompt := <-prompts:
		if !strings.Contains(prompt, `from="t7"`) || !strings.Contains(prompt, "turn 3") || !strings.Contains(prompt, "hc read t7") {
			t.Fatalf("completion prompt = %q", prompt)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for child completion prompt")
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bridge did not stop after input closed")
	}
}

func TestHerdrCompletionMessagesOnlyReportsCompletedTaskTurnsOnce(t *testing.T) {
	notified := make(map[string]uint64)
	waitResult := func(children string) []byte {
		return []byte(`{"children":[` + children + `],"ended":true,"reason":"children","terminal":"t1","turn":0}`)
	}

	messages, err := herdrCompletionMessages(waitResult(strings.Join([]string{
		`{"ended":true,"status":"idle","terminal":"t2","turn":0}`,
		`{"ended":true,"status":"working","terminal":"t3","turn":1}`,
		`{"ended":true,"status":"blocked","terminal":"t4","turn":1}`,
		`{"ended":true,"status":"done","terminal":"t5","turn":1}`,
		`{"ended":true,"status":"idle","terminal":"t6","turn":2}`,
	}, ",")), notified)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %#v, want completions for t5 and t6", messages)
	}
	if !strings.Contains(messages[0], `from="t5"`) || !strings.Contains(messages[1], `from="t6"`) {
		t.Fatalf("messages = %#v, want t5 then t6", messages)
	}

	messages, err = herdrCompletionMessages(waitResult(strings.Join([]string{
		`{"ended":true,"status":"done","terminal":"t5","turn":1}`,
		`{"ended":true,"status":"idle","terminal":"t6","turn":2}`,
		`{"ended":true,"status":"done","terminal":"t5","turn":2}`,
	}, ",")), notified)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "turn 2") {
		t.Fatalf("messages = %#v, want only t5 turn 2", messages)
	}
}

func TestHerdrCompletionMessagesRejectsMalformedWaitResult(t *testing.T) {
	if _, err := herdrCompletionMessages([]byte("not-json"), make(map[string]uint64)); err == nil {
		t.Fatal("malformed hc wait result was accepted")
	}
}

func TestWatchHerdrChildCompletionsTracksTurnsAcrossWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := [][]byte{
		[]byte(`{"children":[{"ended":true,"status":"done","terminal":"t2","turn":1}]}`),
		[]byte(`{"children":[{"ended":true,"status":"done","terminal":"t2","turn":1}]}`),
		[]byte(`{"children":[{"ended":true,"status":"idle","terminal":"t2","turn":2}]}`),
	}
	var calls atomic.Int32
	wait := func(ctx context.Context) ([]byte, error) {
		call := int(calls.Add(1)) - 1
		if call < len(results) {
			return results[call], nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	events := make(chan herdrBridgeEvent, 4)
	go watchHerdrChildCompletions(ctx, wait, events)

	for _, turn := range []string{"turn 1", "turn 2"} {
		select {
		case event := <-events:
			if event.err != nil || !strings.Contains(event.message, turn) {
				t.Fatalf("event = %#v, want %s completion", event, turn)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %s completion", turn)
		}
	}
	select {
	case event := <-events:
		t.Fatalf("unexpected duplicate event: %#v", event)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestEnsureHerdrNotificationBridgeReusesLiveTerminal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	marker := filepath.Join(dir, "args")
	writeFakeHC(t, dir, `
if [ "$2" = "get" ]; then
  printf '%s\n' '{"address":"t9","state":"live"}'
  exit 0
fi
printf '%s\n' "$*" >> "$HC_TEST_MARKER"
`)

	env := append(os.Environ(), "HC_TEST_MARKER="+marker)
	address, err := ensureHerdrNotificationBridge(context.Background(), env, "codex-acp", "/tmp/test-agent.sock")
	if err != nil {
		t.Fatal(err)
	}
	if address != "t9" {
		t.Fatalf("address = %q, want t9", address)
	}
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(args)); got != "label t9 "+herdrNotificationBridgeLabel {
		t.Fatalf("label arguments = %q", got)
	}
}

func TestEnsureHerdrNotificationBridgeStartsTerminal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	marker := filepath.Join(dir, "args")
	writeFakeHC(t, dir, `
printf '%s\n' "$*" >> "$HC_TEST_MARKER"
if [ "$2" = "get" ]; then
  exit 1
fi
printf '%s\n' '{"address":"t12","state":"live"}'
`)
	env := append(os.Environ(), "HC_TEST_MARKER="+marker)

	address, err := ensureHerdrNotificationBridge(context.Background(), env, "codex-acp", "/tmp/test-agent.sock")
	if err != nil {
		t.Fatal(err)
	}
	if address != "t12" {
		t.Fatalf("address = %q, want t12", address)
	}
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	got := string(args)
	if !strings.Contains(got, "run --bg --name "+herdrNotificationBridgeName+" --label "+herdrNotificationBridgeLabel+" --no-notify ccplant agent-provisioner hc-notification-bridge --agent-type codex-acp") {
		t.Fatalf("hc run arguments missing from %q", got)
	}
	if !strings.Contains(got, "--agent-socket /tmp/test-agent.sock") {
		t.Fatalf("hc run socket argument missing from %q", got)
	}
}

func writeFakeHC(t *testing.T, dir, script string) {
	t.Helper()
	path := filepath.Join(dir, "hc")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}
