//go:build e2e

package api

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPreviewParallelBuild(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Needs any
			Uses  string
			With  map[string]string
			Steps []struct {
				Env map[string]string
			}
		}
	}
	path := filepath.Join("..", "..", "..", ".github", "workflows", "pr-preview.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}

	if prebuild := workflow.Jobs["dispatch-frontend-prebuild"]; prebuild.Needs != "prepare" {
		t.Errorf("frontend prebuild must start after preparation alone, got %v", prebuild.Needs)
	}
	deploy := workflow.Jobs["dispatch-deploy"]
	dependencies, ok := deploy.Needs.([]any)
	if !ok || !slices.Contains[[]any, any](dependencies, "prepare") {
		t.Fatalf("dispatch must wait for preparation: %v", deploy.Needs)
	}
	if slices.Contains[[]any, any](dependencies, "dispatch-frontend-prebuild") {
		t.Fatal("the full deployment must handle a frontend cache miss independently")
	}
	if len(deploy.Steps) != 1 {
		t.Fatalf("expected one deployment dispatch step, got %d", len(deploy.Steps))
	}
	for _, role := range []struct {
		target   string
		image    string
		imageEnv string
	}{
		{"api", "ghcr.io/ccplant/ccplant-api", "API_IMAGE"},
		{"ccplant", "ghcr.io/ccplant/ccplant", "CCPLANT_IMAGE"},
	} {
		name := "build-preview-" + role.target
		build := workflow.Jobs[name]
		if build.Needs != "prepare" {
			t.Errorf("%s must start after preparation alone, got %v", name, build.Needs)
		}
		if build.Uses != "./.github/workflows/build-preview-image.yml" ||
			build.With["target"] != role.target || build.With["image"] != role.image ||
			build.With["source_sha"] != "${{ needs.prepare.outputs.source_sha }}" ||
			build.With["release_key"] != "${{ needs.prepare.outputs.release_key }}" {
			t.Errorf("%s must build its own image from the prepared release: %+v", name, build)
		}
		if !slices.Contains[[]any, any](dependencies, name) ||
			deploy.Steps[0].Env[role.imageEnv] != "${{ needs."+name+".outputs.image }}" {
			t.Errorf("dispatch must wait for and use the immutable output from %s", name)
		}
	}
}
