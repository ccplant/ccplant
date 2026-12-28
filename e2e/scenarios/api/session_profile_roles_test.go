//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

const roleCatalogPath = "/admin/api-token-roles"

type profileE2ERole struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Permissions []string `json:"permissions"`
	Roles       []string `json:"roles"`
}

type profileE2ECatalog struct {
	Revision string           `json:"revision"`
	Roles    []profileE2ERole `json:"roles"`
}

// TestSessionProfileRoles checks that the session broker applies an assigned
// nested role even when policy.yaml allows a broader set of operations.
func TestSessionProfileRoles(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true on an isolated test cluster")
	}
	kubeContext, namespace := os.Getenv("E2E_PARAM_KUBE_CONTEXT"), os.Getenv("E2E_PARAM_KUBE_NAMESPACE")
	if kubeContext == "" || namespace == "" {
		t.Fatal("set E2E_PARAM_KUBE_CONTEXT and E2E_PARAM_KUBE_NAMESPACE")
	}
	c := client(t)
	name := strings.ToLower(apitest.UniqueName())
	leafID, roleID := name+"-list", name+"-profile-role"
	var doc profileE2ECatalog
	request(t, c, http.MethodGet, roleCatalogPath, nil, &doc, http.StatusOK)
	doc.Roles = append(doc.Roles,
		profileE2ERole{ID: leafID, Label: leafID, Permissions: []string{"sandbox_policy:list"}},
		profileE2ERole{ID: roleID, Label: roleID, Roles: []string{leafID}},
	)
	request(t, c, http.MethodPut, roleCatalogPath, doc, nil, http.StatusOK)
	t.Cleanup(func() { cleanProfileE2ERoles(t, c, leafID, roleID) })

	var policy struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/sandbox-policies", map[string]any{
		"name": name, "scope": "user", "count_mode": true,
	}, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("sandbox policy did not return an ID")
	}
	policyPath := "/sandbox-policies/" + url.PathEscape(policy.ID)
	t.Cleanup(func() { deleteRoleE2EResource(t, c, policyPath) })
	request(t, c, http.MethodGet, policyPath, nil, nil, http.StatusOK)

	var profile struct {
		ID     string `json:"id"`
		Config struct {
			Roles []string `json:"api_token_roles"`
		} `json:"config"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user",
		"config": map[string]any{
			"api_token_roles": []string{roleID},
			"policy_yaml":     "version: v1\nresources:\n  sandbox-policies:\n    read: true\n",
			"params":          map[string]any{"agent_type": "claude-acp", "session_ttl": "10m"},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile did not return an ID")
	}
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	t.Cleanup(func() { deleteRoleE2EResource(t, c, profilePath) })
	request(t, c, http.MethodGet, profilePath, nil, &profile, http.StatusOK)
	if len(profile.Config.Roles) != 1 || profile.Config.Roles[0] != roleID {
		t.Fatalf("profile did not persist the assigned role: %v", profile.Config.Roles)
	}
	t.Log("created the nested role and verified the saved profile assignment")

	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID, "tags": map[string]any{"e2e_run": name},
		"params": map[string]any{"pool": os.Getenv("E2E_PARAM_POOL"), "agent_type": "claude-acp", "session_ttl": "10m"},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	sessionID := started.SessionID
	if sessionID == "" {
		t.Fatal("session start did not return an ID")
	}
	t.Cleanup(func() { deleteRoleE2EResource(t, c, "/sessions/"+url.PathEscape(sessionID)) })
	pod := waitForRoleE2EPod(t, kubeContext, namespace, sessionID)
	t.Logf("started the session and found its ready Pod %s", pod)

	status, body := callRoleE2EBroker(t, kubeContext, namespace, pod, "/sandbox-policies?scope=user")
	if status != "200" {
		t.Fatalf("broker list with inherited sandbox_policy:list returned HTTP %s", status)
	}
	var listed struct {
		Policies []struct {
			ID string `json:"id"`
		} `json:"sandbox_policies"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal("broker did not return a sandbox policy list")
	}
	found := false
	for _, item := range listed.Policies {
		found = found || item.ID == policy.ID
	}
	if !found {
		t.Fatal("broker list did not include the created policy")
	}
	t.Log("session broker allowed listing the fixture policy (HTTP 200)")

	status, body = callRoleE2EBroker(t, kubeContext, namespace, pod, policyPath)
	var denied struct {
		Message string `json:"message"`
	}
	if status != "403" || json.Unmarshal([]byte(body), &denied) != nil || denied.Message != "Insufficient permissions" {
		t.Fatalf("broker detail without sandbox_policy:read returned HTTP %s, want API permission denial", status)
	}
	t.Log("session broker denied policy detail at the API permission check (HTTP 403)")
}

func deleteRoleE2EResource(t *testing.T, c *apitest.Client, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
		t.Errorf("clean up %s: %v", path, err)
	}
}

func cleanProfileE2ERoles(t *testing.T, c *apitest.Client, leaf, role string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for range 3 {
		var doc profileE2ECatalog
		if err := c.Do(ctx, http.MethodGet, roleCatalogPath, nil, &doc, http.StatusOK); err != nil {
			t.Errorf("read role catalog during cleanup: %v", err)
			return
		}
		kept := make([]profileE2ERole, 0, len(doc.Roles))
		for _, item := range doc.Roles {
			if item.ID != leaf && item.ID != role {
				kept = append(kept, item)
			}
		}
		doc.Roles = kept
		if err := c.Do(ctx, http.MethodPut, roleCatalogPath, doc, nil, http.StatusOK); err == nil {
			return
		}
	}
	t.Error("failed to remove the two E2E roles")
}

func waitForRoleE2EPod(t *testing.T, kubeContext, namespace, id string) string {
	t.Helper()
	if !regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`).MatchString(id) {
		t.Fatal("unexpected session ID format")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, "kubectl", "--context", kubeContext, "-n", namespace,
			"get", "pods", "-l", "agentapi.proxy/session-id="+id, "-o", "json")
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("list session Pods: %v", err)
		}
		var pods struct {
			Items []struct {
				Metadata struct{ Name string }
				Status   struct {
					Conditions []struct{ Type, Status string }
				}
			}
		}
		if err := json.Unmarshal(raw, &pods); err != nil {
			t.Fatalf("decode session Pods: %v", err)
		}
		for _, pod := range pods.Items {
			for _, condition := range pod.Status.Conditions {
				if condition.Type == "Ready" && condition.Status == "True" && pod.Metadata.Name != "" {
					return pod.Metadata.Name
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	t.Fatalf("session %s did not have a ready Pod", id)
	return ""
}

func callRoleE2EBroker(t *testing.T, kubeContext, namespace, pod, path string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "--context", kubeContext, "-n", namespace, "exec", pod, "-c", "agentapi", "--",
		"curl", "-sS", "--max-time", "10", "--unix-socket", "/tmp/ccplant/provisioner.sock",
		"-w", "\n%{http_code}", fmt.Sprintf("http://localhost%s", path))
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("call session broker: %v", err)
	}
	last := strings.LastIndex(string(raw), "\n")
	if last < 0 {
		t.Fatal("session broker command omitted HTTP status")
	}
	return string(raw[last+1:]), string(raw[:last])
}
