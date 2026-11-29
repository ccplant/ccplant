package nativeexecution

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeStartRequiresOutstandingProvision(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"creating", "provisioning", "running", "terminating", "stopped", "error"} {
		t.Run(status, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(runtimeDir, "state.json"), []byte(`{"status":"`+status+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			started := false
			err := Start(root, func() error {
				started = true
				return nil
			})
			want := status == "creating" || status == "provisioning"
			if (err == nil) != want || started != want {
				t.Fatalf("started %v with error %v, want start %v", started, err, want)
			}
		})
	}
}
