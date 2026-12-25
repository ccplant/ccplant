//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestGitHubBrokerRepositoryRouting(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	organization := "e2e-" + tag
	first, second := organization+"/first", organization+"/second"
	var connection struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/admin/github-connections", map[string]any{
		"name": organization, "auth_type": "github_app_user", "test_mode": true,
		"base_url": "https://github.com", "api_url": "https://api.github.com",
		"organizations": []string{organization},
	}, &connection, http.StatusCreated)
	if connection.ID == "" {
		t.Fatal("connection response did not contain an ID")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/admin/github-connections/"+url.PathEscape(connection.ID), nil, nil, http.StatusNoContent)
	})

	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": tag, "scope": "user",
		"config": map[string]any{
			"pool": pool, "github_repositories": []string{first, second},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile response did not contain an ID")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil, http.StatusNoContent)
	})

	var session struct {
		ID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID,
		"tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "connection_id": connection.ID, "agent_type": "pi", "session_ttl": "10m",
		},
	}, &session, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if session.ID == "" {
		t.Fatal("start response did not contain a session ID")
	}
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(session.ID), session.ID, 2*time.Minute)
	})
	status := waitForSessionStatus(t, c, tag, session.ID, 3*time.Minute, "active", "running", "stable", "error", "failed")
	if status == "error" || status == "failed" {
		t.Fatalf("session reached %s before becoming ready", status)
	}
	runner := waitForDinDRunnerID(t, c, session.ID, pool, 30*time.Second)
	pod := networkSandboxPodName(t, namespace, runner)

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const probe = `
set -eu
first=$1
second=$2
denied=$3
export AGENTAPI_GITHUB_BROKER_SOCKET=/tmp/ccplant/provisioner.sock
unset GH_REPO
gh="$HOME/.local/bin/gh"
helper="$HOME/.local/bin/agentapi-github-credential"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
check_diagnostics() {
  # Never copy raw stderr out of the Pod if it contains a credential.
  if grep -Eq '(gh[pousr]_|github_pat_)[A-Za-z0-9_]+|ccplant-e2e-dummy-token|"token"[[:space:]]*:' stderr; then
    echo 'broker diagnostics exposed a credential' >&2
    exit 1
  fi
  if ! grep -Fq "$1" stderr; then
    echo "broker diagnostics did not contain $1" >&2
    exit 1
  fi
}

git init -q
git remote add origin "https://github.com/$first.git"
GH_REPO="$first" "$gh" pr list --repo "$second" --help >/dev/null 2>stderr ||
  { echo 'explicit secondary repository request failed' >&2; exit 1; }
check_diagnostics "Invoking gh with broker credential host=github.com repository=$second"
"$gh" api "repos/$second" --help >/dev/null 2>stderr ||
  { echo 'secondary repository API request failed' >&2; exit 1; }
check_diagnostics "Invoking gh with broker credential host=github.com repository=$second"
"$gh" api 'repos/{owner}/{repo}' --help >/dev/null 2>stderr ||
  { echo 'origin repository request failed' >&2; exit 1; }
check_diagnostics "Invoking gh with broker credential host=github.com repository=$first"

status=0
"$gh" pr list --repo "$denied" >/dev/null 2>stderr || status=$?
[ "$status" -eq 22 ]
check_diagnostics "repository=$denied HTTP 403: repository is not allowed"
status=0
printf 'protocol=https\nhost=github.com\npath=%s.git\n\n' "$denied" |
  "$helper" get >stdout 2>stderr || status=$?
[ "$status" -eq 22 ] && [ ! -s stdout ]
check_diagnostics "repository=$denied HTTP 403: repository is not allowed"

git remote set-url origin "https://github.com/$denied.git"
# This lease has only explicit grants. The default request is also denied.
status=0
"$gh" api rate_limit --help >/dev/null 2>stderr || status=$?
[ "$status" -eq 22 ]
check_diagnostics "repository=$denied HTTP 403: repository is not allowed"
check_diagnostics "Warning: falling back to default credentials"
check_diagnostics "repository=<default> HTTP 403: repository is not allowed"
`
	denied := organization + "/denied"
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--",
		"sh", "-c", probe, "probe", first, second, denied).CombinedOutput()
	if err != nil {
		t.Fatalf("broker repository routing in the session Pod: %v\n%s", err, output)
	}
}
