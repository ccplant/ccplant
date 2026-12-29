package nativeisolation

import (
	"slices"
	"strings"
	"testing"
)

func TestMacStageArguments(t *testing.T) {
	args := []string{"/private/var/test/native-10000/work", "/opt/native/ccplant", "/opt/tools", "10000", "runner-1"}
	for i, values := range [][]string{
		{"relative", "/private/var/test/native-10001/work", "/private/var/../native-10000/work", "/" + strings.Repeat("a", 90) + "/native-10000/work"},
		{"/opt/a\n", "/opt/b\")) (allow default)", "/opt//bin", args[0] + "/home/ccplant"},
		{"/", "/usr", "/opt/..", args[0] + "/build", "/PRIVATE/VAR/TEST/native-10000/tools"},
		{"9999", "010000", "-1", "0", "2147483648"},
		{"", "../", strings.Repeat("a", 97)},
	} {
		for _, v := range values {
			bad := slices.Clone(args)
			bad[i] = v
			if _, err := parseMacStage(bad); err == nil {
				t.Errorf("accepted %q", bad)
			}
		}
	}
	if _, err := parseMacStage(args[:4]); err == nil {
		t.Fatal("accepted missing runner")
	}
	s, err := parseMacStage(args)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DYLD_INSERT_LIBRARIES", "unsafe")
	env := s.environment("L_secret")
	for _, want := range []string{"HOME=" + s.root + "/home", "PROVISIONER_LOCAL_SOCKET=" + s.root + "/runtime/provisioner.sock", "PROVISIONER_TOKEN=L_secret", "SESSION_CONTROL_TOKEN=L_secret", "PATH=/opt/tools/bin:/usr/bin:/bin"} {
		if !slices.Contains(env, want) {
			t.Error(want)
		}
	}
	if strings.Contains(strings.Join(env, " "), "DYLD_") {
		t.Fatal("inherited environment")
	}
	argv := s.sandboxArgs()
	if len(argv) != 6 || argv[0] != "/usr/bin/sandbox-exec" || argv[1] != "-p" || !slices.Equal(argv[3:], []string{s.binary, "native-session-manager", "init-isolated"}) || strings.Contains(strings.Join(argv, " "), "L_secret") {
		t.Fatal("unexpected sandbox invocation")
	}
}

func TestMacSandboxPolicy(t *testing.T) {
	s := macStage{"/private/var/test/native-10000/work", "/opt/native/ccplant", "/opt/tools", 10000, "runner"}
	policy := s.sandboxArgs()[2]
	if !strings.Contains(policy, `(sysctl-name "hw.pagesize_compat")`) {
		t.Fatal("missing Darwin arm64 Go runtime page size query")
	}
	if !strings.HasPrefix(policy, "(version 1)\n(deny default)\n") {
		t.Fatal("missing default denial")
	}
	for _, bad := range []string{"(import", "(allow default", "mach-", "appleevent", "ipc-", "process-info", "process-debug", "mount", "file-link", "file-write*", "network*", "sysctl-write", "privilege", "(subpath \"/\")", "\"/Users", "\"/private/tmp", "\"/tmp", "(subpath \"/usr/bin", "(subpath \"/bin"} {
		if strings.Contains(policy, bad) {
			t.Errorf("unexpected permission %s", bad)
		}
	}
	for _, line := range strings.Split(policy, "\n") {
		if strings.Contains(line, "network-") {
			if !strings.Contains(line, "unix-socket (literal \""+s.root+"/runtime/") || !strings.Contains(line, ".sock\")") {
				t.Error(line)
			}
		}
		if strings.Contains(line, "process-exec") && !strings.Contains(line, "(literal ") && !strings.Contains(line, `(subpath "/opt/tools/bin")`) {
			t.Error(line)
		}
		if strings.Contains(line, "file-write-create") && (!strings.Contains(line, "(require-not (vnode-type SYMLINK))") || !strings.Contains(line, s.root+"/")) {
			t.Error(line)
		}
	}
	for _, name := range []string{"agent", "control", "provisioner"} {
		if strings.Count(policy, s.root+"/runtime/"+name+".sock") != 2 {
			t.Error(name)
		}
	}
}
