package nativeisolation

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDarwinACLListing(t *testing.T) {
	line := "-rw-------  1 501  20  0 Jan  1 12:00 /tmp/a file\n"
	batch := []string{"/tmp/a file"}
	if !plainACLBatch(batch, line) {
		t.Fatal("rejected plain listing")
	}
	for _, bad := range []string{"", line + line, line + " 0: group:everyone allow read\n", strings.Replace(line, "  ", "+ ", 1), strings.TrimSuffix(line, "\n"), strings.Replace(line, "file", "other", 1)} {
		if plainACLBatch(batch, bad) {
			t.Fatal("accepted unexpected listing")
		}
	}
	paths := aclPaths{}
	if paths.add("/tmp/a\nb") == nil || paths.add("/tmp/a\tb") == nil {
		t.Fatal("accepted control character")
	}
}

func TestDarwinHelperACL(t *testing.T) {
	if os.Getenv("CCPLANT_TEST_DARWIN_SANDBOX") != "1" {
		t.Skip("opt in with CCPLANT_TEST_DARWIN_SANDBOX=1")
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Fatal("run as an unprivileged developer")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "plain file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	paths := aclPaths{path: {}, dir: {}}
	if err := paths.check(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/chmod", "+a", "everyone allow list", dir)
	cmd.Env = []string{"LC_ALL=C"}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if paths.check() == nil {
		t.Fatal("accepted extended directory ACL")
	}
}
