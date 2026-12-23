//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKVStoreMigrateProgress(t *testing.T) {
	binary := os.Getenv("E2E_KV_SERVER_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("set E2E_KV_SERVER_BINARY to the absolute path of ccplant-server")
	}

	t.Run("remote libSQL initialization", func(t *testing.T) {
		requested := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case requested <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
		}))
		t.Cleanup(server.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		database := "file:" + filepath.Join(t.TempDir(), "destination.db")
		cmd := exec.CommandContext(ctx, binary, "kv-store", "migrate",
			"--primary-backend", "libsql", "--primary-database-url", server.URL,
			"--secondary-backend", "libsql", "--secondary-database-url", database,
			"--dry-run", "--read-timeout", "2s")
		cmd.Env = []string{}
		output, err := cmd.CombinedOutput()
		select {
		case <-requested:
		default:
			t.Fatalf("libSQL did not reach the fixture: %v, %s", err, output)
		}
		if ctx.Err() != nil || err == nil || !strings.Contains(string(output), "initialize migration stores: context deadline exceeded") {
			t.Fatalf("expected bounded libSQL initialization failure: %v, %s", err, output)
		}
	})

	const (
		sourceSecrets     = "/api/v1/namespaces/source/secrets"
		sourceRecord      = sourceSecrets + "/settings"
		destinationRecord = "/api/v1/namespaces/destination/secrets/settings"
		record            = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"settings","namespace":"source","resourceVersion":"1","labels":{"agentapi.proxy/settings":"true"}}}`
	)
	for _, tc := range []struct {
		name, stall, timeout, failure string
	}{
		{name: "success", timeout: "5s"},
		{name: "source scan", stall: sourceSecrets, timeout: "6s", failure: "list source Secrets"},
		{name: "source re-read", stall: sourceRecord, timeout: "500ms", failure: "re-read source secret/settings"},
		{name: "destination read", stall: destinationRecord, timeout: "500ms", failure: "read destination secret/settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("dry run sent %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
					return
				}
				if r.URL.Path == tc.stall {
					select {
					case <-r.Context().Done():
					case <-t.Context().Done():
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case sourceSecrets:
					fmt.Fprintf(w, `{"apiVersion":"v1","kind":"SecretList","items":[%s]}`, record)
				case "/api/v1/namespaces/source/configmaps":
					fmt.Fprint(w, `{"apiVersion":"v1","kind":"ConfigMapList","items":[]}`)
				case sourceRecord:
					fmt.Fprint(w, record)
				case destinationRecord:
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","code":404}`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
			config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: fixture
  cluster:
    server: %s
contexts:
- name: fixture
  context:
    cluster: fixture
current-context: fixture
`, server.URL)
			if err := os.WriteFile(kubeconfig, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "kv-store", "migrate",
				"--namespace", "source", "--destination-namespace", "destination",
				"--primary-backend", "kubernetes", "--secondary-backend", "kubernetes",
				"--dry-run", "--read-timeout", tc.timeout, "--output", "json")
			cmd.Env = []string{"KUBECONFIG=" + kubeconfig}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			if ctx.Err() != nil {
				t.Fatalf("migrate failed to exit within the test deadline: %v, %s", err, stderr.String())
			}
			progress := stderr.String()
			if !strings.Contains(progress, "Listing source Secrets") {
				t.Fatalf("missing scan progress: %s", progress)
			}
			var result struct {
				Selected int `json:"selected"`
				Copied   int `json:"copied"`
			}
			if err := json.Unmarshal(stdout, &result); err != nil {
				t.Fatalf("stdout is not a JSON result: %v\nstdout: %s\nstderr: %s", err, stdout, stderr.String())
			}
			if tc.failure != "" {
				if err == nil || !strings.Contains(progress, tc.failure) || !strings.Contains(progress, "context deadline exceeded") || result.Copied != 0 {
					t.Fatalf("expected bounded read failure, got %v, result %+v, stderr: %s", err, result, progress)
				}
				if tc.stall == sourceSecrets && !strings.Contains(progress, "Listing source Secrets (elapsed") {
					t.Fatalf("missing progress while waiting for a stalled scan: %s", progress)
				}
				return
			}
			if err != nil || result.Selected != 1 || result.Copied != 1 ||
				!strings.Contains(progress, "Selected 1 record(s)") || !strings.Contains(progress, "Processed 1/1 record(s)") {
				t.Fatalf("expected one completed record, got %v, result %+v, stderr: %s", err, result, progress)
			}
		})
	}
}
