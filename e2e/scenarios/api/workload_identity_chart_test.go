//go:build e2e

package api_test

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWorkloadIdentityChart(t *testing.T) {
	helm := os.Getenv("E2E_HELM")
	if helm == "" {
		helm = "helm"
	}
	render := func(values ...string) (string, error) {
		args := []string{"template", "wif", "../../../chart/session-manager"}
		for _, value := range values {
			args = append(args, "--set", value)
		}
		out, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
		return string(out), err
	}
	defaults, err := render()
	if err != nil {
		t.Fatalf("render default chart: %v\n%s", err, defaults)
	}
	for _, name := range []string{"AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if strings.Contains(defaults, name) {
			t.Fatalf("default chart unexpectedly sets %s", name)
		}
	}

	values := []string{
		"awsWebIdentity.roleArn=arn:aws:iam::123456789012:role/manager",
		"googleWorkloadIdentity.credentialConfigMap=manager-adc",
		"googleWorkloadIdentity.audience=manager-google-audience",
		"session.awsWebIdentity.roleArn=arn:aws:iam::123456789012:role/runner",
		"session.googleWorkloadIdentity.credentialConfigMap=runner-adc",
		"session.googleWorkloadIdentity.audience=runner-google-audience",
		"session.serviceAccount.name=runner",
		"session.podTemplate.spec.containers[0].name=agentapi",
		"session.podTemplate.spec.containers[0].env[0].name=EXISTING",
		"session.podTemplate.spec.containers[0].env[0].value=preserved",
	}
	invalid, err := render(values...)
	if err == nil || !strings.Contains(invalid, "session.serviceAccount.create=true") {
		t.Fatalf("expected a dedicated Session ServiceAccount requirement: %v\n%s", err, invalid)
	}
	values = append(values, "session.serviceAccount.create=true")
	shared, err := render(append(values, "serviceAccount.name=runner")...)
	if err == nil || !strings.Contains(shared, "session.serviceAccount.name must be distinct") {
		t.Fatalf("expected rejection of a shared ServiceAccount: %v\n%s", err, shared)
	}
	out, err := render(values...)
	if err != nil {
		t.Fatalf("render configured chart: %v\n%s", err, out)
	}

	var deployment, session string
	decoder := yaml.NewDecoder(strings.NewReader(out))
	for {
		var doc struct {
			Kind string            `yaml:"kind"`
			Data map[string]string `yaml:"data"`
			Spec yaml.Node         `yaml:"spec"`
		}
		if err := decoder.Decode(&doc); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		switch doc.Kind {
		case "Deployment":
			spec, err := yaml.Marshal(&doc.Spec)
			if err != nil {
				t.Fatal(err)
			}
			deployment = string(spec)
		case "ConfigMap":
			session += doc.Data["session-pod-template.yaml"]
		}
	}
	for _, check := range []struct {
		name, manifest, role, otherRole string
	}{
		{"manager", deployment, "manager", "runner"},
		{"runner", session, "runner", "manager"},
	} {
		t.Run(check.name, func(t *testing.T) {
			for _, value := range []string{"role/" + check.role, check.role + "-adc", check.role + "-google-audience", "GOOGLE_APPLICATION_CREDENTIALS", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
				if !strings.Contains(check.manifest, value) {
					t.Errorf("expected %q in %s", value, check.name)
				}
			}
			for _, value := range []string{"role/" + check.otherRole, check.otherRole + "-adc", check.otherRole + "-google-audience", "subPath:"} {
				if strings.Contains(check.manifest, value) {
					t.Errorf("unexpected %q in %s", value, check.name)
				}
			}
		})
	}
	if !strings.Contains(deployment, "AGENTAPI_K8S_SESSION_SERVICE_ACCOUNT") ||
		!strings.Contains(deployment, "AGENTAPI_K8S_SESSION_POD_TEMPLATE_FILE") ||
		!strings.Contains(session, "name: agentapi") || !strings.Contains(session, "value: preserved") {
		t.Fatal("rendered Session Pod configuration omitted the runner wiring or existing container settings")
	}
}

func TestWorkloadIdentityProfilesChart(t *testing.T) {
	helm := envOrDefault("E2E_HELM", "helm")
	render := func(extra ...string) (string, error) {
		args := []string{"template", "wif", "../../../chart/session-manager"}
		for _, value := range append([]string{
			"session.workloadIdentityProfiles.artifacts.allowedUsers[0]=alice",
			"session.workloadIdentityProfiles.artifacts.serviceAccountName=wif-artifacts",
			"session.workloadIdentityProfiles.artifacts.awsWebIdentity.roleArn=arn:aws:iam::123456789012:role/artifacts",
			"session.workloadIdentityProfiles.artifacts.stock=2",
			"session.workloadIdentityProfiles.analytics.allowedTeams[0]=example/data",
			"session.workloadIdentityProfiles.analytics.serviceAccountName=wif-analytics",
			"session.workloadIdentityProfiles.analytics.googleWorkloadIdentity.credentialConfigMap=analytics-adc",
			"session.workloadIdentityProfiles.analytics.googleWorkloadIdentity.audience=analytics-oidc",
		}, extra...) {
			args = append(args, "--set", value)
		}
		output, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
		return string(output), err
	}

	output, err := render()
	if err != nil {
		t.Fatalf("render workload identity profiles: %v\n%s", err, output)
	}
	for _, expected := range []string{"name: AGENTAPI_K8S_WORKLOAD_IDENTITY_PROFILES", "name: \"wif-artifacts\"", "name: \"wif-analytics\"", "analytics-oidc", "sts.amazonaws.com"} {
		if !strings.Contains(output, expected) {
			t.Errorf("chart did not render %q", expected)
		}
	}
	t.Run("explicit and externally managed service accounts", func(t *testing.T) {
		output, err := render(
			"session.workloadIdentityProfiles.artifacts.serviceAccount.create=true",
			"session.workloadIdentityProfiles.analytics.serviceAccount.create=false",
		)
		if err != nil {
			t.Fatalf("render workload identity profiles: %v\n%s", err, output)
		}
		if !strings.Contains(output, `name: "wif-artifacts"`) || strings.Contains(output, `name: "wif-analytics"`) {
			t.Fatal("expected only the artifacts profile ServiceAccount to be created")
		}
		if !strings.Contains(output, `"serviceAccountName\":\"wif-analytics`) {
			t.Fatal("externally managed ServiceAccount was not passed to the manager")
		}
	})
	for _, invalid := range []string{
		"session.awsWebIdentity.roleArn=arn:aws:iam::123456789012:role/shared",
		"session.workloadIdentityProfiles.analytics.serviceAccountName=wif-artifacts",
		"session.workloadIdentityProfiles.analytics.serviceAccountName=default",
	} {
		if output, err := render(invalid); err == nil {
			t.Errorf("chart accepted %q\n%s", invalid, output)
		}
	}
}
