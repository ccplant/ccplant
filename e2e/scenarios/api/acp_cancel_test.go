//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestACPSessionCancel(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real ACP session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	c := client(t)
	marker := "acp-cancel-" + apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": marker},
		"params": map[string]any{
			"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
			"session_ttl": "10m", "docker": map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound, http.StatusGone); err != nil {
			t.Errorf("delete ACP cancel session: %v", err)
		}
	})

	waitForSessionStatus(t, c, marker, created.SessionID, 4*time.Minute, "active", "stable")
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
	podName := networkSandboxPodName(t, namespace, runnerID)
	pidFile := "/home/agentapi/workdir/repo/." + marker + "-bash-pids"
	logFile := "/tmp/." + marker + "-executor.log"
	startCancellableExecutorBash(t, namespace, podName, pidFile, logFile)
	pids := waitForCancelledBashPIDs(t, namespace, podName, pidFile, logFile, 20*time.Second)

	const promptID = 91001
	sendACPTextPrompt(t, c, created.SessionID, promptID, "Use the terminal tool now to run exactly this command: sleep 300. Do not explain or perform any other action.")
	waitForACPBridgeStatus(t, c, created.SessionID, "running", time.Minute)
	asyncTaskID, toolCallID := waitForACPTerminalRunning(t, c, created.SessionID, 90*time.Second)
	sleepPID := waitForExecutorSleepPID(t, namespace, podName, 20*time.Second)

	cancelBody := map[string]any{
		"jsonrpc": "2.0", "method": "session/cancel",
		"params": map[string]any{"sessionId": created.SessionID},
	}
	request(t, c, http.MethodPost, "/"+url.PathEscape(created.SessionID)+"/rpc", cancelBody, nil, http.StatusOK)
	waitForBashPIDsToExit(t, namespace, podName, append(pids, sleepPID), 20*time.Second)
	waitForACPBridgeStatus(t, c, created.SessionID, "stable", 20*time.Second)
	waitForACPAsyncTaskCancelled(t, c, created.SessionID, asyncTaskID, toolCallID, 20*time.Second)
}

type acpLifecycleUpdate struct {
	Kind        string `json:"sessionUpdate"`
	AsyncTaskID string `json:"asyncTaskId"`
	AsyncState  string `json:"state"`
	ToolCallID  string `json:"toolCallId"`
	Status      string `json:"status"`
}

func readACPLifecycleUpdates(t *testing.T, c *apitest.Client, sessionID string) []acpLifecycleUpdate {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var response struct {
		Messages []struct {
			Params struct {
				Update acpLifecycleUpdate `json:"update"`
			} `json:"params"`
		} `json:"messages"`
	}
	if err := c.Do(ctx, http.MethodGet, "/"+url.PathEscape(sessionID)+"/messages", nil, &response, http.StatusOK); err != nil {
		return nil
	}
	updates := make([]acpLifecycleUpdate, 0, len(response.Messages))
	for _, message := range response.Messages {
		if message.Params.Update.Kind != "" {
			updates = append(updates, message.Params.Update)
		}
	}
	return updates
}

func waitForACPTerminalRunning(t *testing.T, c *apitest.Client, sessionID string, timeout time.Duration) (string, string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []acpLifecycleUpdate
	for time.Now().Before(deadline) {
		last = readACPLifecycleUpdates(t, c, sessionID)
		var asyncTaskID string
		for _, update := range last {
			if update.Kind == "async_task_spawned" && update.AsyncTaskID != "" {
				asyncTaskID = update.AsyncTaskID
			}
			if update.Kind == "tool_call" && update.ToolCallID != "" && update.Status == "in_progress" {
				return asyncTaskID, update.ToolCallID
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("ACP prompt did not start a terminal tool call; lifecycle updates: %+v", last)
	return "", ""
}

func waitForACPAsyncTaskCancelled(t *testing.T, c *apitest.Client, sessionID, asyncTaskID, toolCallID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		asyncCancelled, toolCancelled := asyncTaskID == "", false
		for _, update := range readACPLifecycleUpdates(t, c, sessionID) {
			if update.Kind == "async_task_state_update" && update.AsyncTaskID == asyncTaskID && update.AsyncState == "cancelled" {
				asyncCancelled = true
			}
			if toolCallID == "" || (update.Kind == "tool_call_update" && update.ToolCallID == toolCallID && update.Status == "cancelled") {
				toolCancelled = true
			}
		}
		if asyncCancelled && toolCancelled {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("cancel lifecycle did not converge for async task %q and tool call %q", asyncTaskID, toolCallID)
}

func waitForExecutorSleepPID(t *testing.T, namespace, podName string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "executor", "--",
			"pgrep", "-f", "^sleep 300$").CombinedOutput()
		cancel()
		last = strings.TrimSpace(string(output))
		if err == nil {
			for _, field := range strings.Fields(last) {
				pid, parseErr := strconv.Atoi(field)
				if parseErr == nil && pid > 1 {
					return pid
				}
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("Codex terminal did not start sleep 300 in the executor; last pgrep output %q", last)
	return 0
}

func startCancellableExecutorBash(t *testing.T, namespace, podName, pidFile, logFile string) {
	t.Helper()
	command := "trap '' TERM; sh -c 'trap \"\" TERM; while :; do sleep 1; done' & echo \"$$ $!\" > \"$0\"; wait"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	script := `nohup /opt/ccplant/bin/ccplant executor-client -c "$1" "$2" >"$3" 2>&1 </dev/null &`
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--",
		"sh", "-c", script, "executor-launch", command, pidFile, logFile).CombinedOutput()
	if err != nil {
		t.Fatalf("start executor bash client: %v: %s", err, strings.TrimSpace(string(output)))
	}
}

func waitForCancelledBashPIDs(t *testing.T, namespace, podName, pidFile, logFile string, timeout time.Duration) []int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "executor", "--", "cat", pidFile).CombinedOutput()
		cancel()
		last = strings.TrimSpace(string(output))
		if err == nil {
			fields := strings.Fields(last)
			if len(fields) >= 2 {
				fields = fields[len(fields)-2:]
				pids := make([]int, 0, 2)
				for _, field := range fields {
					pid, parseErr := strconv.Atoi(field)
					if parseErr != nil || pid <= 1 {
						pids = nil
						break
					}
					pids = append(pids, pid)
				}
				if len(pids) == 2 {
					return pids
				}
			}
		}
		time.Sleep(time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	logOutput, _ := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "cat", logFile).CombinedOutput()
	cancel()
	t.Fatalf("bash tool did not publish parent and child PIDs; last output %q; executor client log %q", last, strings.TrimSpace(string(logOutput)))
	return nil
}

func waitForBashPIDsToExit(t *testing.T, namespace, podName string, pids []int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		alive := make([]string, 0, len(pids))
		for _, pid := range pids {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "executor", "--", "kill", "-0", strconv.Itoa(pid)).Run()
			cancel()
			if err == nil {
				alive = append(alive, strconv.Itoa(pid))
			}
		}
		if len(alive) == 0 {
			return
		}
		if time.Now().Add(time.Second).After(deadline) {
			t.Fatalf("session/cancel left bash tool processes alive: %s", strings.Join(alive, ", "))
		}
		time.Sleep(time.Second)
	}
}

func waitForACPBridgeStatus(t *testing.T, c *apitest.Client, sessionID, wanted string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/status"
	last := ""
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var response struct {
			Status string `json:"status"`
		}
		err := c.Do(ctx, http.MethodGet, path, nil, &response, http.StatusOK)
		cancel()
		if err == nil {
			last = response.Status
			if strings.EqualFold(last, wanted) {
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("ACP bridge did not reach %q; last status %q", wanted, last)
}
