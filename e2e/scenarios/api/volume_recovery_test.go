//go:build e2e

package api_test

import (
	"context"
	_ "embed"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestVolumeAutosavePodReplacement(t *testing.T) {
	s := startVolumeSession(t, true)
	s.prompt(t, s.original, 1, 0)
	// Wait for the periodic save without asking the runtime to checkpoint.
	deadline := time.Now().Add(150 * time.Second)
	for {
		saved := s.inspect(t, s.original, "check")
		if saved.Unprompted || saved.Calls < 1 || saved.Prompts != 1 {
			t.Fatal("unexpected conversation while waiting for autosave")
		}
		if saved.Archive != "" {
			t.Logf("automatic archive published after %d fixture calls", saved.Calls)
			fresh := s.replacePod(t, saved.Archive)
			s.checkRestoredConversation(t, fresh, saved)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no automatic archive on the PVC after 150s")
		}
		time.Sleep(5 * time.Second)
	}
}

func TestUnpromptedPodReplacement(t *testing.T) {
	s := startVolumeSession(t, true)
	fresh := s.replacePod(t, "")
	// session/load may succeed, in which case the old marker is removed.
	// Only a still-empty conversation may fall back to a new thread.
	oldThread := s.thread
	s.thread = s.recoveredThread(t)
	s.requirePrompts(t, 0)
	state := s.inspect(t, fresh, "check")
	if state.BootArchive != "" || state.Archive != "" || state.Calls != 0 || state.Prompts != 0 || state.Unprompted != (s.thread != oldThread) {
		t.Fatalf("expected an empty thread after replacement (same thread=%t, marker=%t, calls=%d, prompts=%d)", s.thread == oldThread, state.Unprompted, state.Calls, state.Prompts)
	}
	t.Logf("workspace survived without an archive, same ACP thread=%t", s.thread == oldThread)
	s.prompt(t, fresh, 1, 0)
}

func TestPromptedVolumeSuspendResume(t *testing.T) {
	s := startVolumeSession(t, false)
	s.prompt(t, s.original, 1, 0)
	suspendSession(t, s.c, s.id, 2*time.Minute)
	waitForSessionStatus(t, s.c, s.tag, s.id, 2*time.Minute, "suspended")
	saved := s.inspect(t, s.original, "check")
	if saved.Archive == "" || saved.Calls < 1 || saved.Prompts != 1 || saved.Unprompted {
		t.Fatal("expected a checkpoint with one prompt after suspend")
	}
	request(t, s.c, "POST", "/sessions"+s.route+"/resume", nil, nil, 200, 202)
	waitForSessionStatus(t, s.c, s.tag, s.id, 4*time.Minute, "active", "running", "stable")
	if s.pod(t, "", time.Minute) != s.original {
		t.Fatal("explicit resume should reuse the same Pod and PVC")
	}
	s.checkRestoredConversation(t, s.original, saved)
}

type volumeSession struct {
	c                                         *apitest.Client
	namespace, tag, id, runner, route, thread string
	original                                  volumePod
}

func requireVolumePreview(t *testing.T, c *apitest.Client, ns string) {
	t.Helper()
	pr := regexp.MustCompile(`^ccplant-pr-([1-9][0-9]*)$`).FindStringSubmatch(ns)
	if pr == nil || ns != os.Getenv("E2E_PARAM_POOL") || ns != os.Getenv("E2E_PARAM_MANAGER_NAMESPACE") {
		t.Fatal("pool and manager namespace must both be the same dedicated ccplant-pr-N preview")
	}
	host := regexp.MustCompile(`^https://(ccplant-pr-` + pr[1] + `\.[a-z0-9-]+\.workers\.dev/api/v1|ccplant-api-pr-` + pr[1] + `\.fly\.dev(/api/v1)?)$`)
	version := os.Getenv("E2E_PARAM_EXPECTED_VERSION")
	if !host.MatchString(c.BaseURL) || !regexp.MustCompile(`^preview\.pr-`+pr[1]+`\.[a-f0-9]{40}$`).MatchString(version) {
		t.Fatal("target URL and E2E_PARAM_EXPECTED_VERSION must identify the same PR as the pool")
	}
	var health struct{ Status, Version string }
	request(t, c, "GET", "/health", nil, &health, 200)
	if health.Status != "ok" || health.Version != version {
		t.Fatalf("expected healthy %s, observed version %q", version, health.Version)
	}
}

func startVolumeSession(t *testing.T, replace bool) *volumeSession {
	t.Helper()
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to start a disposable preview session")
	}
	if replace && os.Getenv("E2E_PARAM_ALLOW_POD_REPLACEMENT") != "true" {
		t.Skip("set E2E_PARAM_ALLOW_POD_REPLACEMENT=true to replace the test Pod")
	}
	c, ns, tag := client(t), os.Getenv("E2E_PARAM_MANAGER_NAMESPACE"), apitest.UniqueName()
	requireVolumePreview(t, c, ns)
	profile := volumeProfile(t, c, ns, tag)
	start := map[string]any{
		"scope": "user", "session_profile_id": profile, "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": ns, "agent_type": "codex-acp", "session_ttl": "20m", "docker": map[string]any{"enabled": false}},
	}
	var plan struct {
		DryRun    bool `json:"dry_run"`
		Placement struct{ Transport, Pool string }
	}
	request(t, c, "POST", "/start?dry_run=true", start, &plan, 200)
	if !plan.DryRun || plan.Placement.Transport != "direct_session_runtime" || plan.Placement.Pool != ns {
		t.Fatal("unexpected placement, refusing to start")
	}
	var created struct {
		ID string `json:"session_id"`
	}
	request(t, c, "POST", "/start", start, &created, 200, 201, 202)
	id := created.ID
	if id == "" {
		t.Fatal("missing session ID")
	}
	sessionPath := "/sessions/" + url.PathEscape(id)
	t.Logf("allocated test session %s", id)
	t.Cleanup(func() { deleteAndWaitForNoRunnerOwner(t, c, sessionPath, id, 2*time.Minute) })
	waitForSessionStatus(t, c, tag, id, 4*time.Minute, "active", "running", "stable")
	requirePublicRoute(t, c, tag, id)
	runner := waitForDinDRunnerID(t, c, id, ns, 90*time.Second)
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`).MatchString(runner) {
		t.Fatal("invalid runner ID")
	}
	s := &volumeSession{c: c, namespace: ns, tag: tag, id: id, runner: runner, route: "/" + url.PathEscape(id)}
	s.original = s.pod(t, "", time.Minute)
	s.thread = s.waitForThread(t)
	s.requirePrompts(t, 0)
	before := s.inspect(t, s.original, "check")
	if before.Archive != "" || before.BootArchive != "" || !before.Unprompted || before.Calls != 0 || before.Prompts != 0 {
		t.Fatal("expected a new Codex thread, unprompted marker, zero calls and no archive")
	}
	t.Logf("confirmed unprompted thread on %s (UID %s, PVC UID %s)", s.original.Name, s.original.UID, s.original.ClaimUID)
	return s
}

//go:embed testdata/volume_recovery_fixture.cjs
var volumeFixture string

func volumeProfile(t *testing.T, c *apitest.Client, ns, tag string) string {
	t.Helper()
	var principal struct {
		ID string `json:"principal_id"`
	}
	request(t, c, "GET", "/user/info", nil, &principal, 200)
	if principal.ID == "" {
		t.Fatal("missing preview principal")
	}
	secrets := "/settings/" + url.PathEscape(principal.ID) + "/secrets"
	create := func(path string, input map[string]any) string {
		t.Helper()
		var resource struct{ ID string }
		request(t, c, "POST", path, input, &resource, 201)
		if resource.ID == "" {
			t.Fatal("missing disposable resource ID")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, "DELETE", path+"/"+url.PathEscape(resource.ID), nil, nil, 200, 202, 204, 404); err != nil {
				t.Errorf("remove disposable resource %s: %v", resource.ID, err)
			}
		})
		return resource.ID
	}
	fixture := create(secrets, map[string]any{
		"name": "autosave-" + tag, "tags": []string{"compatible-api-settings"},
		"values": map[string]string{"base_url": "http://127.0.0.1:19677/v1", "api_key": "ccplant-local-autosave-fixture"},
	})
	wrapper := `set -eu
rm -f /tmp/ccplant-__TAG__-ready
node <<'FIXTURE' &
` + volumeFixture + `
FIXTURE
fixture=$!
for attempt in $(seq 1 100); do
  kill -0 "$fixture" || exit 41
  if test -f /tmp/ccplant-__TAG__-ready; then exec {{ .Command }}; fi
  sleep .1
done
exit 42
`
	command := strings.ReplaceAll(wrapper, "__TAG__", tag)
	return create("/session-profiles", map[string]any{
		"name": "autosave-" + tag, "scope": "user", "is_default": false,
		"config": map[string]any{
			"pool":                      ns,
			"params":                    map[string]any{"codex_auth_mode": "openai_compatible", "codex_default_models": map[string]string{"openai_compatible": "gpt-5.2"}},
			"compatible_api_secret_ids": map[string]string{"codex": fixture},
			"command_wrapper_template":  command,
		},
	})
}

func (s *volumeSession) waitForThread(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		var now struct {
			ID string `json:"sessionId"`
		}
		err := s.c.Do(t.Context(), "GET", s.route+"/session", nil, &now, http.StatusOK)
		if err == nil && now.ID != "" {
			return now.ID
		}
		if time.Now().After(deadline) {
			t.Fatalf("public session did not return an ACP thread: %v", err)
		}
		time.Sleep(3 * time.Second)
	}
}

func (s *volumeSession) recoveredThread(t *testing.T) string {
	t.Helper()
	thread := s.waitForThread(t)
	requirePublicRoute(t, s.c, s.tag, s.id)
	if waitForDinDRunnerID(t, s.c, s.id, s.namespace, 90*time.Second) != s.runner {
		t.Fatal("recovery changed runner")
	}
	return thread
}

func (s *volumeSession) requirePrompts(t *testing.T, count int) {
	t.Helper()
	var m struct {
		Count    *int  `json:"userPromptCount"`
		Messages []any `json:"messages"`
	}
	request(t, s.c, "GET", s.route+"/messages", nil, &m, 200)
	if m.Count == nil || *m.Count != count {
		t.Fatalf("expected exactly %d prompt(s) on the public route", count)
	}
	if count < 2 && assistantMarkerPresent(m.Messages, "continued-"+s.tag) {
		t.Fatal("fixture answered on the restored conversation before the follow-up prompt")
	}
}

func (s *volumeSession) prompt(t *testing.T, pod volumePod, turn, previousCalls int) {
	t.Helper()
	text, reply := "Return the local test response.", "saved-"+s.tag
	if turn == 2 {
		text, reply = "Continue after recovery.", "continued-"+s.tag
	}
	request(t, s.c, "POST", s.route+"/rpc", map[string]any{
		"jsonrpc": "2.0", "id": turn, "method": "session/prompt",
		"params": map[string]any{"sessionId": s.thread, "prompt": []map[string]string{{"type": "text", "text": text}}},
	}, nil, 200, 202)
	waitForAssistantConversationMarker(t, s.c, s.id, reply, 2*time.Minute)
	s.requirePrompts(t, turn)
	if s.waitForThread(t) != s.thread {
		t.Fatal("ACP thread changed after prompt")
	}
	state := s.inspect(t, pod, "check")
	if state.Unprompted || state.Calls <= previousCalls || state.Prompts != turn {
		t.Fatalf("unexpected state after prompt %d (marker=%t calls=%d prompts=%d)", turn, state.Unprompted, state.Calls, state.Prompts)
	}
	t.Logf("verified turn %d on the same thread (%d model requests)", turn, state.Calls)
}

func (s *volumeSession) checkRestoredConversation(t *testing.T, pod volumePod, saved volumeState) {
	t.Helper()
	if s.recoveredThread(t) != s.thread {
		t.Fatal("recovery opened a new ACP conversation")
	}
	waitForAssistantConversationMarker(t, s.c, s.id, "saved-"+s.tag, 45*time.Second)
	s.requirePrompts(t, 1)
	after := s.inspect(t, pod, "check")
	// Codex may send auxiliary requests. Check the actual user turn count
	// in both the public API and persisted ACP history to detect replay.
	if after.BootArchive != saved.Archive || after.Calls < saved.Calls || after.Prompts != 1 || after.Unprompted {
		t.Fatalf("unexpected restored conversation (archive matches=%t, calls=%d, prompts=%d)", after.BootArchive == saved.Archive, after.Calls, after.Prompts)
	}
	t.Logf("same workspace, archive, ACP thread and reply after recovery (model requests %d -> %d)", saved.Calls, after.Calls)
	s.prompt(t, pod, 2, after.Calls)
}
