package nativeisolation

import (
	"errors"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Keep policy generation portable so the exact sandbox-exec input can be
// regression tested on non-Darwin builders. Only canonical, literal paths are
// interpolated. The helper separately authenticates their ownership and contents.
var macPath = regexp.MustCompile(`^/[a-zA-Z0-9_./-]+$`)
var macIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)

var macDirs = []string{"home", "workdir", "tmp", "build", "runtime"}

type macStage struct {
	root, binary, tools string
	uid                 int
	runner              string
}

func parseMacStage(a []string) (macStage, error) {
	bad := errors.New("invalid Darwin stage")
	if len(a) != 5 {
		return macStage{}, bad
	}
	uid, err := strconv.Atoi(a[3])
	if err != nil || uid < 10000 || uid > 1000000255 || strconv.Itoa(uid) != a[3] || !macIdentifier.MatchString(a[4]) {
		return macStage{}, bad
	}
	for _, p := range a[:3] {
		if !macPath.MatchString(p) || filepath.Clean(p) != p || filepath.Dir(p) == "/" {
			return macStage{}, bad
		}
	}
	s := macStage{a[0], a[1], a[2], uid, a[4]}
	if !strings.HasSuffix(s.root, "/native-"+a[3]+"/work") || len(s.root+"/runtime/provisioner.sock") >= 104 {
		return macStage{}, bad
	}
	for _, p := range []string{s.tools, s.binary} {
		if strings.HasPrefix(strings.ToLower(p)+"/", strings.ToLower(filepath.Dir(s.root))+"/") || strings.HasPrefix(strings.ToLower(s.root)+"/", strings.ToLower(p)+"/") {
			return macStage{}, bad
		}
	}
	return s, nil
}

func (s macStage) environment(token string) []string {
	return []string{
		"PATH=" + s.tools + "/bin:/usr/bin:/bin", "HOME=" + s.root + "/home", "TMPDIR=" + s.root + "/tmp",
		"XDG_RUNTIME_DIR=" + s.root + "/runtime", "AGENTAPI_NATIVE_SESSION_ROOT=" + s.root,
		"AGENTAPI_BUILD_DIR=" + s.root + "/build", "CCPLANT_BINARY_PATH=" + s.binary,
		"AGENTAPI_SESSION_ID=" + s.runner, "AGENTAPI_PORT=9000", "AGENTAPI_LOCAL_SOCKET=" + s.root + "/runtime/agent.sock",
		"PROVISIONER_LOCAL_SOCKET=" + s.root + "/runtime/provisioner.sock",
		"PROVISIONER_PROXY_URL=http://127.0.0.1:9080", "PROVISIONER_TOKEN=" + token,
		"SESSION_CONTROL_TOKEN=" + token, "POD_NAME=" + s.runner, "POD_NAMESPACE=native", "CCPLANT_ISOLATED=1",
	}
}

func (s macStage) sandboxArgs() []string {
	// Do not import system.sb or a compatibility profile. New operations,
	// including IPC and privilege changes, must remain denied by default.
	var b strings.Builder
	b.WriteString(`(version 1)
(deny default)
(allow file-read-data (literal "/"))
(allow process-fork)
(allow signal (target self))
(allow sysctl-read (sysctl-name "hw.ncpu") (sysctl-name "hw.pagesize") (sysctl-name "hw.pagesize_compat") (sysctl-name "kern.osrelease") (sysctl-name "kern.osversion"))
(allow file-read* file-map-executable (subpath "/usr/lib") (subpath "/System/Library/Frameworks") (subpath "/System/Library/PrivateFrameworks") (subpath "/System/Library/dyld"))
(allow file-read* (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom"))
(allow file-read* file-write-data (literal "/dev/null"))
`)
	for _, p := range []string{s.root, s.binary, s.tools + "/bin", "/usr/bin", "/bin"} {
		for dir := p; ; dir = filepath.Dir(dir) {
			b.WriteString("(allow file-read-metadata (literal \"" + dir + "\"))\n")
			if dir == "/" {
				break
			}
		}
	}
	for _, p := range []string{s.binary, "/bin/sh", "/bin/bash", "/bin/echo", "/bin/cat", "/bin/ls", "/bin/pwd", "/bin/mkdir", "/bin/rm", "/bin/sleep", "/usr/bin/true", "/usr/bin/false", "/usr/bin/id"} {
		b.WriteString("(allow file-read* file-map-executable process-exec (literal \"" + p + "\"))\n")
	}
	b.WriteString("(allow file-read* file-map-executable process-exec (subpath \"" + s.tools + "/bin\"))\n")
	for _, d := range macDirs {
		path := "(subpath \"" + s.root + "/" + d + "\")"
		b.WriteString("(allow file-read* file-write-data file-write-unlink file-write-mode " + path + ")\n")
		b.WriteString("(allow file-write-create (require-all " + path + " (require-not (vnode-type SYMLINK))))\n")
	}
	for _, name := range []string{"agent", "provisioner", "control"} {
		path := "(literal \"" + s.root + "/runtime/" + name + ".sock\")"
		b.WriteString("(allow network-bind network-inbound (local unix-socket " + path + "))\n")
		b.WriteString("(allow network-outbound (remote unix-socket " + path + "))\n")
	}
	return []string{"/usr/bin/sandbox-exec", "-p", b.String(), s.binary, "native-session-manager", "init-isolated"}
}
