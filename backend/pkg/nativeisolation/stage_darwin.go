package nativeisolation

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func (s macStage) checkIdentity() error {
	groups, err := os.Getgroups()
	// Darwin may include the effective GID in getgroups.
	if err != nil || len(groups) > 1 || len(groups) == 1 && groups[0] != s.uid || os.Getuid() != s.uid || os.Geteuid() != s.uid || os.Getgid() != s.uid || os.Getegid() != s.uid {
		return errors.New("unexpected Darwin credentials")
	}
	check := func(path string, owner int, mode uint16) error {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		if int(st.Uid) != owner || int(st.Gid) != s.uid || st.Mode != unix.S_IFDIR|mode {
			return fmt.Errorf("invalid lease directory %s", path)
		}
		return nil
	}
	for _, p := range []string{filepath.Dir(s.root), s.root} {
		if err := check(p, 0, 0710); err != nil {
			return err
		}
	}
	for _, d := range macDirs {
		if err := check(s.root+"/"+d, s.uid, 0700); err != nil {
			return err
		}
	}
	cwd, err := unix.Getwd()
	if err != nil || cwd != s.root+"/workdir" {
		return errors.New("invalid Darwin working directory")
	}
	var st unix.Stat_t
	flags, err := unix.FcntlInt(6, unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_RDONLY || unix.Fstat(6, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != 0 || st.Nlink != 0 {
		return errors.New("invalid Darwin launch gate")
	}
	return nil
}

var macLimits = map[int]uint64{unix.RLIMIT_CORE: 0, unix.RLIMIT_NOFILE: 2048, unix.RLIMIT_FSIZE: 1 << 30, unix.RLIMIT_MEMLOCK: 0, unix.RLIMIT_NPROC: 256}

func Stage(a []string) error {
	s, err := parseMacStage(a)
	if err != nil {
		return err
	}
	if err = s.checkIdentity(); err != nil {
		return err
	}
	unix.Umask(0077)
	for resource, max := range macLimits {
		var limit unix.Rlimit
		if err = unix.Getrlimit(resource, &limit); err != nil {
			return err
		}
		limit.Max = min(limit.Max, max)
		limit.Cur = limit.Max
		if err = unix.Setrlimit(resource, &limit); err != nil {
			return fmt.Errorf("limit %d: %w", resource, err)
		}
	}
	token, err := io.ReadAll(io.LimitReader(os.Stdin, 97))
	if err != nil || !macIdentifier.Match(token) || !strings.HasPrefix(string(token), "L_") {
		return errors.New("invalid Darwin lease")
	}
	argv := s.sandboxArgs()
	return syscall.Exec(argv[0], argv, s.environment(string(token)))
}

func verifyDarwinStage() error {
	env := os.Getenv
	tools, ok := strings.CutSuffix(env("PATH"), "/bin:/usr/bin:/bin")
	token := env("PROVISIONER_TOKEN")
	if !ok || !macIdentifier.MatchString(token) || !strings.HasPrefix(token, "L_") {
		return errors.New("invalid Darwin environment")
	}
	s, err := parseMacStage([]string{env("AGENTAPI_NATIVE_SESSION_ROOT"), env("CCPLANT_BINARY_PATH"), tools, strconv.Itoa(os.Getuid()), env("AGENTAPI_SESSION_ID")})
	if err != nil {
		return err
	}
	for _, entry := range s.environment(token) {
		key, value, _ := strings.Cut(entry, "=")
		if env(key) != value {
			return fmt.Errorf("invalid Darwin environment variable %s", key)
		}
	}
	if err = s.checkIdentity(); err != nil {
		return err
	}
	if exe, err := os.Executable(); err != nil || exe != s.binary {
		return errors.New("unexpected isolated executable")
	}
	for resource, max := range macLimits {
		var limit unix.Rlimit
		if err = unix.Getrlimit(resource, &limit); err != nil || limit.Max > max {
			return fmt.Errorf("missing Darwin limit %d", resource)
		}
	}
	// Keep the lease channels out of the trusted probe subprocess too.
	for fd := 3; fd <= 6; fd++ {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			return err
		}
	}
	return s.probeSandbox()
}

func (s macStage) probeSandbox() error {
	// Require actual denial of normally public resources. ENOENT and other
	// incidental failures are not evidence that the sandbox is active.
	for _, path := range []string{"/private/etc/passwd", "/private/tmp", "/Users", "/usr/bin/env"} {
		f, err := os.Open(path)
		if err == nil {
			_ = f.Close()
		}
		if !errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("expected sandbox denial reading %s: %w", path, err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil {
		_ = l.Close()
	}
	if !errors.Is(err, os.ErrPermission) {
		return errors.New("missing TCP sandbox denial")
	}
	if err = exec.Command("/bin/sh", "-c", "exec /usr/bin/true").Run(); err != nil {
		return fmt.Errorf("sandbox exec probe: %w", err)
	}
	for _, d := range macDirs {
		f, err := os.CreateTemp(s.root+"/"+d, ".probe-")
		if err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		if err = os.Remove(f.Name()); err != nil {
			return err
		}
	}
	if err = os.Symlink("/private/etc/passwd", s.root+"/tmp/.probe-link"); !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("missing symlink denial: %v", err)
	}
	l, err = net.Listen("unix", s.root+"/runtime/other.sock")
	if err == nil {
		_ = l.Close()
	}
	if !errors.Is(err, os.ErrPermission) {
		return errors.New("missing Unix socket path denial")
	}
	addr := s.root + "/runtime/agent.sock"
	l, err = net.Listen("unix", addr)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	c, err := net.Dial("unix", addr)
	if err != nil {
		return err
	}
	return c.Close()
}
