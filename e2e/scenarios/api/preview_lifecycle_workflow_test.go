//go:build e2e

package api

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewLifecycleWorkflow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		workflowPath  string
		conclusion    string
		event         string
		prNumber      string
		headSHA       string
		state         string
		repository    string
		labels        string
		ciCount       string
		wantAction    string
		wantSourceSHA string
	}{
		{name: "successful current CI deploys", workflowPath: ".github/workflows/ci.yml", conclusion: "success", event: "pull_request", prNumber: "42", headSHA: "abc123", state: "open", repository: "ccplant/ccplant", labels: `[ {"name":"preview"} ]`, ciCount: "0", wantAction: "deploy", wantSourceSHA: "abc123"},
		{name: "stale CI does nothing", workflowPath: ".github/workflows/ci.yml", conclusion: "success", event: "pull_request", prNumber: "42", headSHA: "old", state: "open", repository: "ccplant/ccplant", labels: `[ {"name":"preview"} ]`, ciCount: "0"},
		{name: "closed PR with missing workflow association is destroyed", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "success", event: "pull_request", headSHA: "abc123", state: "closed", repository: "ccplant/ccplant", labels: `[ {"name":"preview"} ]`, ciCount: "1", wantAction: "destroy"},
		{name: "open PR without label is destroyed", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "success", event: "pull_request", headSHA: "abc123", state: "open", repository: "ccplant/ccplant", labels: `[]`, ciCount: "1", wantAction: "destroy"},
		{name: "labeled PR with successful CI deploys", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "success", event: "pull_request", headSHA: "abc123", state: "open", repository: "ccplant/ccplant", labels: `[ {"name":"preview"} ]`, ciCount: "1", wantAction: "deploy", wantSourceSHA: "abc123"},
		{name: "labeled PR waits for CI", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "success", event: "pull_request", headSHA: "abc123", state: "open", repository: "ccplant/ccplant", labels: `[ {"name":"preview"} ]`, ciCount: "0"},
		{name: "fork PR does nothing", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "success", event: "pull_request", headSHA: "abc123", state: "closed", repository: "someone/fork", labels: `[]`, ciCount: "1"},
		{name: "failed signal does nothing", workflowPath: ".github/workflows/pr-preview-signal.yml", conclusion: "failure", event: "pull_request", headSHA: "abc123", state: "closed", repository: "ccplant/ccplant", labels: `[]`, ciCount: "1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.Abs(filepath.Join("..", "..", ".."))
			if err != nil {
				t.Fatal(err)
			}
			tmp := t.TempDir()
			fakeGH := filepath.Join(tmp, "gh")
			fake := `#!/usr/bin/env bash
set -euo pipefail
if [[ "$2" == *"/commits/"*"/pulls" ]]; then
  printf '[{"number":42,"head":{"sha":"%s","repo":{"full_name":"ccplant/ccplant"}}}]\n' "$MOCK_CURRENT_SHA"
elif [[ "$2" == *"/pulls/"* ]]; then
  printf '{"state":"%s","head":{"sha":"%s","repo":{"full_name":"%s"}},"labels":%s}\n' \
    "$MOCK_STATE" "$MOCK_CURRENT_SHA" "$MOCK_HEAD_REPOSITORY" "$MOCK_LABELS"
else
  printf '%s\n' "$MOCK_CI_COUNT"
fi
`
			if err := os.WriteFile(fakeGH, []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(tmp, "output")
			cmd := exec.Command("bash", filepath.Join(root, ".github", "scripts", "resolve-preview-lifecycle.sh"))
			cmd.Env = append(os.Environ(),
				"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GITHUB_OUTPUT="+output,
				"GITHUB_REPOSITORY=ccplant/ccplant",
				"WORKFLOW_PATH="+tt.workflowPath,
				"WORKFLOW_CONCLUSION="+tt.conclusion,
				"WORKFLOW_EVENT="+tt.event,
				"WORKFLOW_PR_NUMBER="+tt.prNumber,
				"WORKFLOW_HEAD_SHA="+tt.headSHA,
				"MOCK_STATE="+tt.state,
				"MOCK_CURRENT_SHA=abc123",
				"MOCK_HEAD_REPOSITORY="+tt.repository,
				"MOCK_LABELS="+tt.labels,
				"MOCK_CI_COUNT="+tt.ciCount,
			)
			combined, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("resolver failed: %v\n%s", err, combined)
			}
			got, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			values := parseGitHubOutput(string(got))
			if values["action"] != tt.wantAction || values["source_sha"] != tt.wantSourceSHA {
				t.Fatalf("unexpected output: action=%q source_sha=%q; log:\n%s", values["action"], values["source_sha"], combined)
			}
			wantPRNumber := tt.prNumber
			if wantPRNumber == "" && tt.conclusion == "success" {
				wantPRNumber = "42"
			}
			if values["pr_number"] != wantPRNumber {
				t.Fatalf("pr_number=%q, want %q", values["pr_number"], wantPRNumber)
			}
		})
	}
}

func parseGitHubOutput(output string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			panic(fmt.Sprintf("invalid GitHub output line %q", line))
		}
		values[key] = value
	}
	return values
}
