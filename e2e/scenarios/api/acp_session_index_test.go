//go:build e2e

package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type acpIndexE2ERow struct {
	ID    string `json:"sessionId"`
	Title string `json:"title"`
	Meta  struct {
		JetBrains struct {
			AIR struct {
				Archived     *bool    `json:"archived"`
				Capabilities []string `json:"capabilities"`
			} `json:"air"`
		} `json:"jetbrains"`
	} `json:"_meta"`
}

type acpIndexE2EPage struct {
	Sessions []acpIndexE2ERow `json:"sessions"`
	Next     string           `json:"nextCursor"`
}

func acpIndexE2ECall(t *testing.T, c *apitest.Client, method string, params any, output any) {
	t.Helper()
	var reply struct {
		Result json.RawMessage    `json:"result"`
		Error  struct{ Code int } `json:"error"`
	}
	request(t, c, http.MethodPost, "/acp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, &reply, http.StatusOK)
	if reply.Error.Code != 0 {
		t.Fatalf("%s returned error code %d", method, reply.Error.Code)
	}
	if output != nil {
		if err := json.Unmarshal(reply.Result, output); err != nil {
			t.Fatalf("%s returned an invalid result: %v", method, err)
		}
	}
}

func TestACPSessionIndex(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL is required")
	}
	c := client(t)
	cwd := "/workspace/" + apitest.UniqueName()
	var info acpIndexE2ERow
	acpIndexE2ECall(t, c, "initialize", map[string]any{"_meta": map[string]any{"jetbrains": map[string]any{"air": map[string]any{
		"version": 1, "capabilities": []string{"sessionIndex"},
	}}}}, &info)
	for _, cap := range []string{"sessionIndex", "sessionBatchGet", "sessionRename", "sessionArchive", "sessionListSubscribe"} {
		if !slices.Contains(info.Meta.JetBrains.AIR.Capabilities, cap) {
			t.Fatalf("initialize did not advertise %s", cap)
		}
	}
	ids := make([]string, 0, 3)
	tags := make([]string, 0, 3)
	for _, agent := range []string{"codex-acp", "claude-acp", "pi"} {
		tag := apitest.UniqueName()
		var created struct {
			ID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", map[string]any{
			"scope": "user", "tags": map[string]string{"cwd": cwd, "e2e_run": tag},
			"params": map[string]any{"pool": pool, "agent_type": agent, "session_ttl": "10m", "docker": map[string]bool{"enabled": false}},
		}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
		if created.ID == "" {
			t.Fatal("start response omitted session_id")
		}
		ids = append(ids, created.ID)
		tags = append(tags, tag)
		t.Cleanup(func() {
			deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.ID), created.ID, 2*time.Minute)
		})
	}
	for i, id := range ids {
		waitForSessionStatus(t, c, tags[i], id, 4*time.Minute, "active", "running", "stable")
		var page acpIndexE2EPage
		acpIndexE2ECall(t, c, "_session/batch_get", map[string]any{"sessionIds": []string{id}}, &page)
		if (len(page.Sessions) == 1) != (i < 2) {
			t.Fatalf("unexpected batch result for adapter %d", i)
		}
	}
	list := func(cursor, archived string) acpIndexE2EPage {
		var page acpIndexE2EPage
		acpIndexE2ECall(t, c, "session/list", map[string]any{"cwd": cwd, "cursor": cursor, "_meta": map[string]any{
			"jetbrains": map[string]any{"air": map[string]any{"list": map[string]any{"limit": 1, "archived": archived}}},
		}}, &page)
		return page
	}
	first := list("", "unarchived")
	if len(first.Sessions) != 1 || first.Next == "" {
		t.Fatal("session index did not return a bounded first page")
	}
	id := first.Sessions[0].ID
	var subscribed struct {
		ID string `json:"subscriptionId"`
	}
	acpIndexE2ECall(t, c, "_session/list/subscribe", map[string]string{"cwd": cwd}, &subscribed)
	if subscribed.ID == "" {
		t.Fatal("missing index subscription ID")
	}
	acpIndexE2ECall(t, c, "_session/rename", map[string]string{"sessionId": id, "title": "  Index  renamed "}, nil)
	for range 2 {
		acpIndexE2ECall(t, c, "_session/archive", map[string]string{"sessionId": id}, nil)
	}
	assertACPIndexChange(t, c, subscribed.ID, id)
	acpIndexE2ECall(t, c, "_session/list/unsubscribe", map[string]string{"subscriptionId": subscribed.ID}, nil)
	second := list(first.Next, "unarchived")
	if len(second.Sessions) != 1 || second.Sessions[0].ID == id || second.Next != "" {
		t.Fatal("cursor did not advance past the archived anchor")
	}
	archived := list("", "archived")
	if len(archived.Sessions) != 1 || archived.Sessions[0].ID != id || archived.Sessions[0].Title != "Index renamed" {
		t.Fatal("archived session did not retain its public ID and title")
	}
	acpIndexE2ECall(t, c, "_session/unarchive", map[string]string{"sessionId": id}, nil)
	var batch acpIndexE2EPage
	acpIndexE2ECall(t, c, "_session/batch_get", map[string]any{"sessionIds": []string{id, "missing-" + apitest.UniqueName(), ids[2]}}, &batch)
	if len(batch.Sessions) != 1 || batch.Sessions[0].ID != id ||
		batch.Sessions[0].Meta.JetBrains.AIR.Archived == nil || *batch.Sessions[0].Meta.JetBrains.AIR.Archived {
		t.Fatal("batch get did not return only the restored session")
	}

	var token tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal", "permissions": []string{"session:read"},
		"expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &token, http.StatusCreated)
	cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(token.Token.ID))
	readOnly := c.WithBearer(token.PlaintextToken)
	// The permission check runs before the JSON-RPC method is dispatched.
	request(t, readOnly, http.MethodGet, "/user/info", nil, nil, http.StatusOK)
	request(t, readOnly, http.MethodPost, "/acp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "_session/archive",
		"params": map[string]string{"sessionId": id},
	}, nil, http.StatusForbidden)
	var unchanged acpIndexE2EPage
	acpIndexE2ECall(t, c, "_session/batch_get", map[string]any{"sessionIds": []string{id}}, &unchanged)
	if len(unchanged.Sessions) != 1 || unchanged.Sessions[0].ID != id || unchanged.Sessions[0].Meta.JetBrains.AIR.Archived == nil || *unchanged.Sessions[0].Meta.JetBrains.AIR.Archived {
		t.Fatal("denied archive changed the restored session")
	}
}

func assertACPIndexChange(t *testing.T, c *apitest.Client, subID, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/acp?subscriptionId="+url.QueryEscape(subID), nil)
	if err != nil {
		t.Fatal("could not create subscription request")
	}
	req.Header.Set("Accept", "text/event-stream")
	switch os.Getenv("E2E_AUTH_TYPE") {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+os.Getenv("E2E_AUTH_VALUE"))
	case "api-key":
		req.Header.Set("X-API-Key", os.Getenv("E2E_AUTH_VALUE"))
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal("could not connect to index subscription")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("index subscription returned HTTP %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		var event struct {
			Method string `json:"method"`
			Params struct {
				ID       string           `json:"subscriptionId"`
				Sessions []acpIndexE2ERow `json:"sessions"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(data), &event) != nil || event.Method != "_session/list/changes" || event.Params.ID != subID {
			t.Fatal("invalid index subscription event")
		}
		for _, row := range event.Params.Sessions {
			if row.ID == id && row.Title == "Index renamed" && row.Meta.JetBrains.AIR.Archived != nil && *row.Meta.JetBrains.AIR.Archived {
				return
			}
		}
	}
	t.Fatal("index subscription did not deliver the archived row")
}
