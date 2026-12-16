//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type acpConfigOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
	} `json:"options"`
}

func TestCodexHiddenModelReasoningEffort(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Codex ACP session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a preview Session Manager pool")
	}
	model := envOrDefault("E2E_PARAM_MODEL", "gpt-5.6-sol")

	c := client(t)
	tag := "codex-hidden-model-effort-" + apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": "codex-acp", "model": model, "session_ttl": "10m",
			"docker": map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	var info struct {
		SessionID     string            `json:"sessionId"`
		ConfigOptions []acpConfigOption `json:"configOptions"`
	}
	request(t, c, http.MethodGet, "/"+url.PathEscape(created.SessionID)+"/session", nil, &info, http.StatusOK)
	if info.SessionID == "" {
		t.Fatal("GET /session did not expose the ACP session ID")
	}

	modelOption := findACPConfigOption(info.ConfigOptions, "model")
	if modelOption == nil || modelOption.CurrentValue != model {
		t.Fatalf("current model option = %+v, want %q", modelOption, model)
	}
	effortOption := findACPConfigOption(info.ConfigOptions, "reasoning_effort")
	if effortOption == nil {
		t.Fatalf("reasoning_effort option missing for explicitly selected model %q: %+v", model, info.ConfigOptions)
	}
	values := acpConfigOptionValues(*effortOption)
	for _, want := range []string{"low", "medium", "high", "xhigh", "max", "ultra"} {
		if !slices.Contains(values, want) {
			t.Fatalf("reasoning_effort options = %v, missing %q", values, want)
		}
	}

	var updated struct {
		Result struct {
			ConfigOptions []acpConfigOption `json:"configOptions"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	request(t, c, http.MethodPost, "/"+url.PathEscape(created.SessionID)+"/rpc", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/set_config_option",
		"params": map[string]any{
			"sessionId": info.SessionID,
			"configId":  "reasoning_effort",
			"value":     "high",
		},
	}, &updated, http.StatusOK)
	if updated.Error != nil {
		t.Fatalf("set reasoning_effort failed: %d %s", updated.Error.Code, updated.Error.Message)
	}
	updatedEffort := findACPConfigOption(updated.Result.ConfigOptions, "reasoning_effort")
	if updatedEffort == nil || updatedEffort.CurrentValue != "high" {
		t.Fatalf("updated reasoning_effort = %+v, want high", updatedEffort)
	}
	t.Logf("model %s advertised efforts %v and accepted high", model, values)
}

func findACPConfigOption(options []acpConfigOption, id string) *acpConfigOption {
	for i := range options {
		if options[i].ID == id {
			return &options[i]
		}
	}
	return nil
}

func acpConfigOptionValues(option acpConfigOption) []string {
	values := make([]string, 0, len(option.Options))
	for _, candidate := range option.Options {
		values = append(values, candidate.Value)
	}
	return values
}
