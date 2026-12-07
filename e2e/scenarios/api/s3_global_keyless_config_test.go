//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestS3GlobalKeylessConfig verifies the deployed Session Manager boundary:
// one shared S3 config, explicit feature enablement, no static AWS credentials,
// and an IRSA-ready ServiceAccount token/role annotation.
func TestS3GlobalKeylessConfig(t *testing.T) {
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	wantBucket := strings.TrimSpace(os.Getenv("E2E_PARAM_S3_BUCKET"))
	wantRole := strings.TrimSpace(os.Getenv("E2E_PARAM_S3_ROLE_ARN"))
	if namespace == "" || wantBucket == "" || wantRole == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE, E2E_PARAM_S3_BUCKET, and E2E_PARAM_S3_ROLE_ARN are required")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	deploymentRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "deployment", "-l", "app.kubernetes.io/component=session-manager", "-o", "json").Output()
	if err != nil {
		t.Fatalf("get Session Manager deployment: %v", err)
	}
	serviceAccount, automount, env, err := s3DeploymentConfig(deploymentRaw)
	if err != nil {
		t.Fatal(err)
	}
	if env["AGENTAPI_S3_BUCKET"] != wantBucket {
		t.Fatalf("AGENTAPI_S3_BUCKET=%q, want %q", env["AGENTAPI_S3_BUCKET"], wantBucket)
	}
	if env["AGENTAPI_WORKSPACE_ENABLED"] != "true" {
		t.Fatalf("AGENTAPI_WORKSPACE_ENABLED=%q, want true", env["AGENTAPI_WORKSPACE_ENABLED"])
	}
	if env["AGENTAPI_SESSION_PERSISTENCE_ENABLED"] != "false" {
		t.Fatalf("AGENTAPI_SESSION_PERSISTENCE_ENABLED=%q, want false", env["AGENTAPI_SESSION_PERSISTENCE_ENABLED"])
	}
	if _, exists := env["AGENTAPI_WORKSPACE_S3_BUCKET"]; exists {
		t.Fatal("feature-specific S3 bucket is set; scenario requires inheritance from the shared S3 config")
	}
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AGENTAPI_S3_ACCESS_KEY_ID", "AGENTAPI_S3_SECRET_ACCESS_KEY"} {
		if _, exists := env[name]; exists {
			t.Fatalf("static credential %s must be absent in keyless mode", name)
		}
	}
	if !automount {
		t.Fatal("Session Manager Pod must automount its ServiceAccount token for IRSA")
	}

	serviceAccountRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "serviceaccount", serviceAccount, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get Session Manager ServiceAccount: %v", err)
	}
	var account struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(serviceAccountRaw, &account); err != nil {
		t.Fatalf("decode Session Manager ServiceAccount: %v", err)
	}
	if got := account.Metadata.Annotations["eks.amazonaws.com/role-arn"]; got != wantRole {
		t.Fatalf("IRSA role annotation=%q, want %q", got, wantRole)
	}
}

func s3DeploymentConfig(raw []byte) (string, bool, map[string]string, error) {
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						ServiceAccountName           string `json:"serviceAccountName"`
						AutomountServiceAccountToken *bool  `json:"automountServiceAccountToken"`
						Containers                   []struct {
							Name string `json:"name"`
							Env  []struct {
								Name  string `json:"name"`
								Value string `json:"value"`
							} `json:"env"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &deployments); err != nil {
		return "", false, nil, fmt.Errorf("decode Session Manager deployment: %w", err)
	}
	if len(deployments.Items) != 1 {
		return "", false, nil, fmt.Errorf("expected exactly one Session Manager deployment, got %d", len(deployments.Items))
	}
	spec := deployments.Items[0].Spec.Template.Spec
	for _, container := range spec.Containers {
		if container.Name != "session-manager" {
			continue
		}
		env := make(map[string]string, len(container.Env))
		for _, item := range container.Env {
			env[item.Name] = item.Value
		}
		return spec.ServiceAccountName, spec.AutomountServiceAccountToken != nil && *spec.AutomountServiceAccountToken, env, nil
	}
	return "", false, nil, fmt.Errorf("session-manager container not found")
}
