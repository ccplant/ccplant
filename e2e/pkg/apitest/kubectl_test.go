package apitest

import (
	"context"
	"reflect"
	"testing"
)

func TestKubectlCommand(t *testing.T) {
	t.Run("default executable and ordered args", func(t *testing.T) {
		t.Setenv("E2E_KUBECTL", "")
		cmd := KubectlCommand(context.Background(), "fixture-ns", "get", "pod", "fixture")
		want := []string{"kubectl", "-n", "fixture-ns", "get", "pod", "fixture"}
		if !reflect.DeepEqual(cmd.Args, want) {
			t.Fatalf("command args = %#v, want %#v", cmd.Args, want)
		}
	})

	t.Run("override is one executable and preserves args", func(t *testing.T) {
		const wrapper = "/tmp/e2e kubectl wrapper"
		t.Setenv("E2E_KUBECTL", "  "+wrapper+"  ")
		cmd := KubectlCommand(context.Background(), "preview-ns", "create", "-f", "-")
		want := []string{wrapper, "-n", "preview-ns", "create", "-f", "-"}
		if cmd.Path != wrapper || !reflect.DeepEqual(cmd.Args, want) {
			t.Fatalf("command path/args = %q %#v, want %q %#v", cmd.Path, cmd.Args, wrapper, want)
		}
	})
}
