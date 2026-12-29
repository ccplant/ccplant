package nativeisolation

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// CCPLANT_TEST_DARWIN_SANDBOX=1 go test -count=1 -run '^TestDarwinSandboxExec$' .
func TestDarwinSandboxExec(t *testing.T) {
	if os.Getenv("CCPLANT_TEST_DARWIN_SANDBOX") != "1" {
		t.Skip("opt in with CCPLANT_TEST_DARWIN_SANDBOX=1")
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Fatal("run as an unprivileged developer")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CCPLANT_SANDBOX_CHILD") == "1" {
		root := filepath.Dir(self)
		s := macStage{root: root, binary: self, tools: filepath.Dir(root) + "/tools"}
		if err := s.probeSandbox(); err != nil {
			t.Fatalf("production sandbox probe: %v", err)
		}
		// Signal zero checks permission without delivering a signal. Never target
		// a replacement parent if the original test runner has exited.
		parent := os.Getppid()
		if parent <= 1 || strconv.Itoa(parent) != os.Getenv("CCPLANT_SANDBOX_PARENT") {
			t.Fatal("sandbox test parent changed")
		}
		if err := syscall.Kill(parent, 0); !errors.Is(err, syscall.EPERM) {
			t.Errorf("expected EPERM checking signal permission against test parent, got %v", err)
		}
		checkDarwinSandbox(t, root)
		return
	}

	base, err := os.MkdirTemp("/private/tmp", "ccp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	root, sibling := base+"/A", base+"/B"
	for _, dir := range []string{root, sibling} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range macDirs {
		if err := os.Mkdir(root+"/"+d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(sibling, 0777); err != nil {
		t.Fatal(err)
	}
	marker := sibling + "/marker"
	if err := os.WriteFile(marker, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(marker, 0666); err != nil {
		t.Fatal(err)
	}
	link := root + "/workdir/link"
	if err := os.Symlink(marker, link); err != nil {
		t.Fatal(err)
	}
	// Establish that ordinary filesystem permissions permit both operations.
	f, err := os.OpenFile(link, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Preserve Go's embedded Mach-O signature byte for byte on a fresh inode.
	binary := root + "/test"
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, data, 0700); err != nil {
		t.Fatal(err)
	}
	s := macStage{root: root, binary: binary, tools: base + "/tools"}
	args := s.sandboxArgs()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// Replace only the ccplant subcommand with the test runner arguments.
	cmd := exec.CommandContext(ctx, args[0], append(args[1:4], "-test.run=^TestDarwinSandboxExec$")...)
	cmd.Dir = root + "/workdir"
	cmd.Env = []string{"CCPLANT_TEST_DARWIN_SANDBOX=1", "CCPLANT_SANDBOX_CHILD=1",
		"CCPLANT_SANDBOX_PARENT=" + strconv.Itoa(os.Getpid()),
		"HOME=" + root + "/home", "TMPDIR=" + root + "/tmp", "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandbox-exec: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "untouched" {
		t.Fatalf("sibling marker changed: %v", err)
	}
	if b, err := os.ReadFile(root + "/workdir/own"); err != nil || string(b) != "ok" {
		t.Fatalf("missing child write: %v", err)
	}
}

func checkDarwinSandbox(t *testing.T, root string) {
	own := root + "/workdir/own"
	if err := os.WriteFile(own, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(own); err != nil || string(b) != "ok" {
		t.Fatalf("own read: %v", err)
	}
	for _, path := range []string{filepath.Dir(root) + "/B/marker", root + "/workdir/link"} {
		for _, flag := range []int{os.O_RDONLY, os.O_WRONLY} {
			f, err := os.OpenFile(path, flag, 0)
			if err == nil {
				_ = f.Close()
			}
			if !errors.Is(err, os.ErrPermission) {
				t.Errorf("expected denial opening %s with flags %d, got %v", path, flag, err)
			}
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil {
		_ = l.Close()
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("expected TCP denial, got %v", err)
	}
	addr := root + "/runtime/agent.sock"
	l, err = net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	peer, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = peer.Close()
	if out, err := exec.Command("/bin/sh", "-c", "exec /usr/bin/true").CombinedOutput(); err != nil {
		t.Fatalf("fork/exec: %v\n%s", err, out)
	}
}
