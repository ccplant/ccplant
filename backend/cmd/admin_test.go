package cmd

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminRunnersUnixEndpointFromEnv(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "admin.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/admin/session-runners?scope=system" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"session_runners":[{"id":"socket-runner"}]}`))
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTAPI_KEY", "")

	for _, endpoint := range []string{"unix://" + socket, "http+unix://" + url.PathEscape(socket)} {
		t.Setenv("AGENTAPI_PROXY_ENDPOINT", endpoint)
		cmd := newAdminCommand()
		var output strings.Builder
		cmd.SetOut(&output)
		cmd.SetArgs([]string{"runners", "--json"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("endpoint %q: %v", endpoint, err)
		}
		if !strings.Contains(output.String(), "socket-runner") {
			t.Fatalf("endpoint %q: unexpected output %q", endpoint, output.String())
		}
	}
}

func executeAdmin(t *testing.T, server *httptest.Server, args ...string) (string, error) {
	t.Helper()
	cmd := newAdminCommand()
	var output strings.Builder
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(append([]string{"--endpoint", server.URL, "--api-key", "secret"}, args...))
	err := cmd.Execute()
	return output.String(), err
}

func TestAdminRunners(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/session-runners" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("Authorization = %q", got)
		}
		if got := r.URL.Query().Get("scope"); got != "system" {
			t.Fatalf("scope = %q", got)
		}
		_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","manager_name":"native","pool":"default","status":"running","session_id":"session-1","online":true,"connectivity":{"state":"online","source":"direct_runtime"},"workload_state":"present","manager_connectivity":"offline"}]}`))
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "runners")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"RUNNER ID", "LIFECYCLE", "RUNNER", "WORKLOAD", "MANAGER", "runner-1", "running", "online", "present", "offline", "session-1", "native", "default"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("output %q does not contain %q", output, expected)
		}
	}
}

func TestAdminDeleteRunnerRejectsUnknownManagerConnectivity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected request = %s %s", r.Method, r.URL.String())
		}
		_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","online":true,"manager_connectivity":"unknown"}]}`))
	}))
	defer server.Close()

	_, err := executeAdmin(t, server, "runners", "delete", "runner-1", "--confirm", "--force")
	if err == nil || !strings.Contains(err.Error(), "connectivity is unknown") {
		t.Fatalf("err = %v", err)
	}
}

func TestAdminCleanupOfflineRunnersPreview(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/admin/session-runners" {
			t.Fatalf("request = %s %s", r.Method, r.URL.String())
		}
		_, _ = w.Write([]byte(`{"session_runners":[{"id":"offline-1","manager_id":"manager-1","session_id":"session-1","online":false},{"id":"online-1","manager_id":"manager-1","online":true}]}`))
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "runners", "cleanup-offline")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 || !strings.Contains(output, "offline-1") || strings.Contains(output, "online-1") || !strings.Contains(output, "--confirm") {
		t.Fatalf("requests = %d, output = %q", requests, output)
	}
}

func TestAdminDeleteRunner(t *testing.T) {
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","online":true}]}`))
		case http.MethodDelete:
			deletes++
			if r.URL.Path != "/admin/session-runners/runner-1" || r.URL.Query().Get("manager_id") != "manager-1" || r.URL.Query().Has("force") {
				t.Fatalf("request = %s", r.URL.String())
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("method = %s", r.Method)
		}
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "runners", "delete", "runner-1", "--confirm")
	if err != nil {
		t.Fatal(err)
	}
	if deletes != 1 || !strings.Contains(output, "Deleted runner runner-1") {
		t.Fatalf("deletes = %d, output = %q", deletes, output)
	}
}

func TestAdminDeleteOfflineRunnerRequiresForce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected request = %s %s", r.Method, r.URL.String())
		}
		_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","online":false}]}`))
	}))
	defer server.Close()

	_, err := executeAdmin(t, server, "runners", "delete", "runner-1", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
}

func TestAdminDeleteOfflineRunnerForce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","online":false}]}`))
			return
		}
		if r.Method != http.MethodDelete || r.URL.Query().Get("force") != "true" {
			t.Fatalf("request = %s %s", r.Method, r.URL.String())
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if _, err := executeAdmin(t, server, "runners", "delete", "runner-1", "--confirm", "--force"); err != nil {
		t.Fatal(err)
	}
}

func TestAdminDeleteRunnerRequiresConfirmation(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	_, err := executeAdmin(t, server, "runners", "delete", "runner-1")
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("err = %v", err)
	}
}

func TestAdminCleanupOfflineRunnersConfirmed(t *testing.T) {
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"session_runners":[{"id":"offline/1","manager_id":"manager-1","online":false},{"id":"offline-2","manager_id":"manager-2","online":false},{"id":"online-1","manager_id":"manager-1","online":true},{"id":"unknown-1","manager_id":"manager-3","online":false,"manager_connectivity":"unknown"}]}`))
		case http.MethodDelete:
			if r.URL.Query().Get("force") != "true" || r.URL.Query().Get("manager_id") == "" {
				t.Fatalf("query = %v", r.URL.Query())
			}
			deleted = append(deleted, r.URL.EscapedPath()+"?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("method = %s", r.Method)
		}
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "runners", "cleanup-offline", "--confirm")
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 2 || !strings.Contains(deleted[0], "offline%2F1") || !strings.Contains(output, "Cleaned up 2 of 2") || strings.Contains(output, "online-1") || strings.Contains(output, "unknown-1") {
		t.Fatalf("deleted = %v, output = %q", deleted, output)
	}
}

func TestAdminCleanupOfflineRunnersContinuesAfterFailure(t *testing.T) {
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"session_runners":[{"id":"offline-1","manager_id":"manager-1","online":false},{"id":"offline-2","manager_id":"manager-2","online":false}]}`))
			return
		}
		deletes++
		if strings.HasSuffix(r.URL.Path, "offline-1") {
			http.Error(w, "failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "runners", "cleanup-offline", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "failed to clean up 1") {
		t.Fatalf("err = %v", err)
	}
	if deletes != 2 || !strings.Contains(output, "[FAILED] offline-1") || !strings.Contains(output, "[DELETED] offline-2") {
		t.Fatalf("deletes = %d, output = %q", deletes, output)
	}
}

func TestAdminSessionJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sessions":[{"session_id":"session-1","user_id":"user-1","status":"running","started_at":"2026-09-30T00:00:00Z","port":8080}]}`))
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "--json", "session", "session-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, `"session_id": "session-1"`) || !strings.Contains(output, `"status": "running"`) {
		t.Fatalf("unexpected output: %s", output)
	}
}

func TestAdminSessionLogsResolveRunner(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/admin/session-runners":
			_, _ = w.Write([]byte(`{"session_runners":[{"id":"runner-1","manager_id":"manager-1","session_id":"session-1"}]}`))
		case "/admin/session-runners/runner-1/logs":
			if r.URL.Query().Get("manager_id") != "manager-1" || r.URL.Query().Get("session_id") != "session-1" || r.URL.Query().Get("scope") != "system" || r.URL.Query().Get("tail") != "42" {
				t.Fatalf("query = %v", r.URL.Query())
			}
			_, _ = w.Write([]byte(`{"lines":["first","second"],"source":"pod/runner-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "logs", "session", "session-1", "--tail", "42")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || output != "first\nsecond\n" {
		t.Fatalf("requests = %d, output = %q", requests, output)
	}
}

func TestAdminManagerLogs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/session-managers/manager-1/logs" || r.URL.Query().Get("tail") != "200" {
			t.Fatalf("request = %s", r.URL.String())
		}
		_, _ = w.Write([]byte(`{"lines":["manager log"],"source":"daemon"}`))
	}))
	defer server.Close()

	output, err := executeAdmin(t, server, "logs", "session-manager", "manager-1")
	if err != nil {
		t.Fatal(err)
	}
	if output != "manager log\n" {
		t.Fatalf("output = %q", output)
	}
}

func TestAdminLogsRejectInvalidTail(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	_, err := executeAdmin(t, server, "logs", "runner", "runner-1", "--tail", "0")
	if err == nil || !strings.Contains(err.Error(), "between 1 and 5000") {
		t.Fatalf("err = %v", err)
	}
}

func TestAdminMigrateProfileInputs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("expected authenticated POST")
		}
		switch r.URL.Path {
		case "/session-profiles/private/migrate-inputs":
			http.Error(w, "fixture-sensitive", http.StatusForbidden)
		case "/session-profiles/legacy/migrate-inputs":
			_, _ = w.Write([]byte(`{"inputs":3,"applied":` + r.URL.Query().Get("apply") + `, "extra":"fixture-sensitive"}`))
		default:
			t.Error("unexpected path")
		}
	}))
	defer server.Close()
	out, err := executeAdmin(t, server, "migrate-profile-inputs", "legacy")
	if err != nil || !strings.Contains(out, "preview") || strings.Contains(out, "fixture-sensitive") {
		t.Fatalf("preview: %q %v", out, err)
	}
	out, err = executeAdmin(t, server, "migrate-profile-inputs", "--apply", "private", "legacy")
	if err == nil || !strings.Contains(out, "HTTP 403") || !strings.Contains(out, "migrated") || strings.Contains(out+err.Error(), "fixture-sensitive") {
		t.Fatalf("apply: %q %v", out, err)
	}
}

func TestAdminMigrateAllProfileInputs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("missing authentication")
		}
		if r.URL.Path == "/session-profiles" {
			if r.Method != http.MethodGet || r.URL.Query().Get("scope") != "user" {
				t.Error("expected personal listing")
			}
			extra := ""
			if r.URL.Query().Get("include_available_team_profiles") == "true" {
				extra = `,{"id":"available","scope":"team"}`
			}
			_, _ = w.Write([]byte(`{"session_profiles":[{"id":"mine","scope":"user"},{"id":"legacy"},{"id":"mine","scope":"user"},{"id":"shared","scope":"team"}` + extra + `]}`))
			return
		}
		if r.Method != http.MethodPost {
			t.Error("expected migration POST")
		}
		_, _ = w.Write([]byte(`{"inputs":1,"applied":` + r.URL.Query().Get("apply") + `}`))
	}))
	defer server.Close()
	out, err := executeAdmin(t, server, "migrate-profile-inputs", "--all")
	if err != nil || strings.Count(out, "preview") != 2 || !strings.Contains(out, "mine") || !strings.Contains(out, "legacy") || strings.Contains(out, "shared") {
		t.Fatalf("personal: %q %v", out, err)
	}
	out, err = executeAdmin(t, server, "migrate-profile-inputs", "--all", "--include-teams", "--apply")
	if err != nil || strings.Count(out, "migrated") != 4 || !strings.Contains(out, "available") || !strings.Contains(out, "shared") {
		t.Fatalf("with teams: %q %v", out, err)
	}
	for _, args := range [][]string{{}, {"--all", "mine"}, {"--include-teams", "mine"}} {
		if _, err := executeAdmin(t, server, append([]string{"migrate-profile-inputs"}, args...)...); err == nil {
			t.Errorf("accepted invalid selection %v", args)
		}
	}
}

func TestAdminMigrateAllListFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("unexpected write")
		}
		http.Error(w, "fixture-sensitive", http.StatusForbidden)
	}))
	defer server.Close()
	out, err := executeAdmin(t, server, "migrate-profile-inputs", "--all", "--apply")
	if err == nil || strings.Contains(out+err.Error(), "fixture-sensitive") {
		t.Fatal("expected sanitized listing failure")
	}
}
