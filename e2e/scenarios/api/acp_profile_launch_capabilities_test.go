//go:build e2e

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestACPProfileLaunchCapabilities(t *testing.T) {
	selection := map[string][]string{"interactive": {"fs.readTextFile", "plan"}, "autonomous": {}}
	testACPProfileLaunchCapabilities(t, "pi", selection,
		`{"fs":{"readTextFile":true,"writeTextFile":false},"terminal":false}`)
}

func TestACPLaunchCapabilityDefaults(t *testing.T) {
	testACPProfileLaunchCapabilities(t, "codex-acp", nil,
		`{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"elicitation":{"form":{},"url":{}}}`)
}

func testACPProfileLaunchCapabilities(t *testing.T, agentType string, selection map[string][]string, interactiveOffer string) {
	t.Helper()
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	c := client(t)
	name := apitest.UniqueName()
	tag := map[string]string{"e2e_run": name}
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	params := map[string]any{"pool": pool, "agent_type": agentType, "session_ttl": "10m", "docker": map[string]bool{"enabled": false}}
	config := map[string]any{"params": params}
	if selection != nil {
		config["acp_capabilities"] = selection
	}
	var profile struct {
		ID     string `json:"id"`
		Config struct {
			Capabilities map[string][]string `json:"acp_capabilities"`
		} `json:"config"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user", "config": config,
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}
	schedulePath := ""
	t.Cleanup(func() { cleanupScheduledRuntimeFailure(t, c, searchPath, schedulePath, profile.ID) })
	profile.Config.Capabilities = nil
	request(t, c, http.MethodGet, "/session-profiles/"+url.PathEscape(profile.ID), nil, &profile, http.StatusOK)
	if !reflect.DeepEqual(profile.Config.Capabilities, selection) {
		t.Fatalf("stored ACP capabilities = %v, want %v", profile.Config.Capabilities, selection)
	}
	startConfig := map[string]any{"scope": "user", "session_profile_id": profile.ID, "tags": tag, "params": params}
	var interactive triggerResult
	request(t, c, http.MethodPost, "/start", startConfig, &interactive, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if interactive.SessionID == "" {
		t.Fatal("interactive start returned no session ID")
	}
	waitForSessionStatus(t, c, name, interactive.SessionID, 4*time.Minute, "active", "running", "stable")
	assertACPClientOffer(t, c, interactive.SessionID, interactiveOffer)
	deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(interactive.SessionID), interactive.SessionID, 2*time.Minute)

	var schedule scheduleState
	request(t, c, http.MethodPost, "/schedules", map[string]any{
		"name": name, "scope": "user", "status": "active", "scheduled_at": time.Now().UTC().Add(time.Hour),
		"session_config": startConfig,
	}, &schedule, http.StatusCreated)
	if schedule.ID == "" {
		t.Fatal("schedule creation returned no ID")
	}
	schedulePath = "/schedules/" + url.PathEscape(schedule.ID)
	var autonomous triggerResult
	requestScheduledTrigger(t, c, schedulePath+"/trigger", &autonomous)
	if autonomous.SessionID == "" {
		t.Fatal("scheduled start returned no session ID")
	}
	assertACPClientOffer(t, c, autonomous.SessionID,
		`{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false}`)
}

func assertACPClientOffer(t *testing.T, c *apitest.Client, sessionID, expected string) {
	t.Helper()
	var result struct {
		Negotiated struct {
			Client map[string]any `json:"clientCapabilities"`
		} `json:"negotiatedCapabilities"`
	}
	request(t, c, http.MethodGet, "/"+url.PathEscape(sessionID)+"/session", nil, &result, http.StatusOK)
	var want map[string]any
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Negotiated.Client, want) {
		t.Fatalf("ACP initialize offer = %+v, want %+v", result.Negotiated.Client, want)
	}
}
