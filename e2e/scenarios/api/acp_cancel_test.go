//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	pidFile := "/home/agentapi/workdir/." + marker + "-bash-pids"
	const promptID = 91001
	command := "trap '' TERM; sh -c 'trap \"\" TERM; while :; do sleep 1; done' & echo \"$$ $!\" > " + pidFile + "; wait"
	sendACPTextPrompt(t, c, created.SessionID, promptID, "Use the bash tool to run exactly this command and wait for it: `"+command+"`")
	pids := waitForCancelledBashPIDs(t, namespace, podName, pidFile, time.Minute)
	waitForACPBridgeStatus(t, c, created.SessionID, "running", time.Minute)

	cancelBody := map[string]any{
		"jsonrpc": "2.0", "method": "session/cancel",
		"params": map[string]any{"sessionId": created.SessionID},
	}
	request(t, c, http.MethodPost, "/"+url.PathEscape(created.SessionID)+"/rpc", cancelBody, nil, http.StatusOK)
	waitForBashPIDsToExit(t, namespace, podName, pids, 20*time.Second)
	waitForACPBridgeStatus(t, c, created.SessionID, "stable", 20*time.Second)
	waitForACPCancelledResult(t, c, created.SessionID, promptID, 20*time.Second)
}

func waitForCancelledBashPIDs(t *testing.T, namespace, podName, pidFile string, timeout time.Duration) []int {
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
			if len(fields) == 2 {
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
	t.Fatalf("bash tool did not publish parent and child PIDs; last output %q", last)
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

func waitForACPCancelledResult(t *testing.T, c *apitest.Client, sessionID string, promptID int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	last := "cancelled result not present"
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var response struct {
			Messages []struct {
				ID     json.RawMessage `json:"id"`
				Result struct {
					StopReason string `json:"stopReason"`
				} `json:"result"`
			} `json:"messages"`
		}
		err := c.Do(ctx, http.MethodGet, path, nil, &response, http.StatusOK)
		cancel()
		if err == nil {
			for _, message := range response.Messages {
				if string(message.ID) == fmt.Sprint(promptID) && message.Result.StopReason == "cancelled" {
					return
				}
			}
			last = fmt.Sprintf("received %d messages without prompt %d cancelled result", len(response.Messages), promptID)
		} else {
			last = err.Error()
		}
		time.Sleep(time.Second)
	}
	t.Fatal(last)
}
