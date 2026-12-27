//go:build e2e

package api_test

import (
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
	params := map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m", "docker": map[string]bool{"enabled": false}}
	selection := map[string][]string{"interactive": {"fs.readTextFile", "plan"}, "autonomous": {}}
	config := map[string]any{"acp_capabilities": selection, "params": params}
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
	assertACPClientOffer(t, c, interactive.SessionID, true)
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
	assertACPClientOffer(t, c, autonomous.SessionID, false)
}

func assertACPClientOffer(t *testing.T, c *apitest.Client, sessionID string, wantRead bool) {
	t.Helper()
	var result struct {
		Negotiated struct {
			Client *struct {
				FS struct {
					Read  bool `json:"readTextFile"`
					Write bool `json:"writeTextFile"`
				} `json:"fs"`
				Plan *struct{} `json:"plan"`
			} `json:"clientCapabilities"`
		} `json:"negotiatedCapabilities"`
	}
	request(t, c, http.MethodGet, "/"+url.PathEscape(sessionID)+"/session", nil, &result, http.StatusOK)
	offer := result.Negotiated.Client
	if offer == nil || offer.FS.Read != wantRead || offer.FS.Write || offer.Plan != nil {
		t.Fatalf("unexpected Pi initialize offer (want readTextFile=%v): %+v", wantRead, offer)
	}
}
