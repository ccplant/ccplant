//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionManagerSecretsOnlyInstall(t *testing.T) {
	ccplantBinary := requiredSecretsOnlyEnv(t, "E2E_CCPLANT_BINARY")
	namespace := requiredSecretsOnlyEnv(t, "E2E_SESSION_MANAGER_NAMESPACE")
	c := client(t)
	release := apitest.UniqueName()

	var registration struct {
		RegistrationToken string `json:"registration_token"`
		Manager           struct {
			ID string `json:"id"`
		} `json:"manager"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]any{
		"name": release, "scope": "user",
	}, &registration, http.StatusCreated)
	if registration.RegistrationToken == "" || registration.Manager.ID == "" {
		t.Fatal("registration response did not contain a token and manager ID")
	}

	secretNames := []string{release + "-parent", release + "-internal", release + "-provisioner"}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		args := append([]string{"delete", "secret"}, secretNames...)
		args = append(args, "--ignore-not-found=true")
		if output, err := apitest.KubectlCommand(ctx, namespace, args...).CombinedOutput(); err != nil {
			t.Errorf("delete Secret-only fixtures: %v: %s", err, strings.TrimSpace(string(output)))
		}
		if err := c.Do(ctx, http.MethodDelete, "/session-managers/"+url.PathEscape(registration.Manager.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete Secret-only manager: %v", err)
		}
	})

	tokenFile := filepath.Join(t.TempDir(), "registration-token")
	if err := os.WriteFile(tokenFile, []byte(registration.RegistrationToken), 0o600); err != nil {
		t.Fatalf("write registration token: %v", err)
	}
	serviceAccount := release + "-session"
	baseArgs := []string{
		"session-manager", "install",
		"--upstream", c.BaseURL,
		"--namespace", namespace,
		"--release", release,
		"--session-service-account", serviceAccount,
		"--secrets-only",
	}
	firstArgs := append(append([]string{}, baseArgs...), "--registration-token-file", tokenFile)
	runSecretsOnlyCLI(t, ccplantBinary, firstArgs...)

	// A reconcile without the one-time token must reuse the existing credentials.
	runSecretsOnlyCLI(t, ccplantBinary, baseArgs...)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, name := range secretNames {
		if output, err := apitest.KubectlCommand(ctx, namespace, "get", "secret", name, "-o", "name").CombinedOutput(); err != nil {
			t.Fatalf("get expected Secret %s: %v: %s", name, err, strings.TrimSpace(string(output)))
		}
	}
	parentSecret := release + "-parent"
	if output, err := apitest.KubectlCommand(ctx, namespace, "get", "secret", parentSecret, "-o", "jsonpath={.data.manager-id}").CombinedOutput(); err != nil || len(output) == 0 {
		t.Fatalf("connection Secret does not contain manager-id: %v", err)
	}
	if output, err := apitest.KubectlCommand(ctx, namespace, "get", "secret", parentSecret, "-o", "jsonpath={.data.pool}").CombinedOutput(); err != nil {
		t.Fatalf("inspect connection Secret pool key: %v", err)
	} else if len(output) != 0 {
		t.Fatal("connection Secret unexpectedly contains installer-owned pool")
	}
	for resource, names := range map[string][]string{
		"serviceaccount": {serviceAccount},
		"deployment":     {release},
		"service":        {release},
		"configmap":      {release + "-session-config"},
		"role":           {release},
		"rolebinding":    {release},
		"lease":          {release},
	} {
		for _, name := range names {
			if output, err := apitest.KubectlCommand(ctx, namespace, "get", resource, name, "-o", "name").CombinedOutput(); err == nil {
				t.Fatalf("Secret-only install unexpectedly created %s %s: %s", resource, name, strings.TrimSpace(string(output)))
			}
		}
	}
}

func requiredSecretsOnlyEnv(t *testing.T, name string) string {
	t.Helper()
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	return value
}

func runSecretsOnlyCLI(t *testing.T, binary string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), "AGENTAPI_KEY=")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run ccplant session-manager install --secrets-only: %v: %s", err, strings.TrimSpace(string(output)))
	}
}
