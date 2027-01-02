package nativeisolation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Stage runs only in a newly cloned namespace. Never return to an ordinary
// worker thread once mount, credential or seccomp state starts changing.
func Stage(a []string) error {
	runtime.LockOSThread()
	if len(a) != 5 || os.Getpid() != 1 || os.Getuid() != 0 {
		return errors.New("invalid stage")
	}
	uid, err := strconv.Atoi(a[3])
	if err != nil || uid < 10000 {
		return errors.New("invalid uid")
	}
	token, err := io.ReadAll(os.Stdin)
	if err != nil || !identifier.Match(token) {
		return errors.New("missing lease")
	}
	if err = unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	unix.Umask(0022)
	root := a[0] + "/root"
	if err = unix.Mount("tmpfs", root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=1536m,nr_inodes=100000,mode=755"); err != nil {
		return err
	}
	for _, d := range []string{
		"/usr",
		"/usr/bin",
		"/usr/lib",
		"/usr/local",
		"/proc",
		"/etc",
		"/etc/ssl",
		"/etc/ssl/certs",
		"/dev",
		"/dev/pts",
		"/dev/shm",
		"/tmp",
		"/session",
		"/session/home",
		"/session/build",
		"/session/workdir",
		"/session/runtime",
		"/session/tmp",
	} {
		if err = os.Mkdir(root+d, 0755); err != nil {
			return err
		}
		if d == "/tmp" || d == "/dev/shm" || len(d) > 9 && d[:9] == "/session/" {
			if err = os.Chown(root+d, uid, uid); err != nil {
				return err
			}
			if err = os.Chmod(root+d, 0700); err != nil {
				return err
			}
		}
	}
	for name, dest := range map[string]string{"bin": "usr/bin", "lib": "usr/lib", "lib64": "usr/lib64"} {
		if err = os.Symlink(dest, root+"/"+name); err != nil {
			return err
		}
	}
	bind := func(src, dst string, device bool) error {
		if err := unix.Mount(src, root+dst, "", unix.MS_BIND, ""); err != nil {
			return err
		}
		flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY | unix.MS_NOSUID)
		if !device {
			flags |= unix.MS_NODEV
		}
		return unix.Mount("", root+dst, "", flags, "")
	}
	for dst, src := range map[string]string{"/usr/bin": "/usr/bin", "/usr/lib": "/usr/lib", "/usr/local": a[2]} {
		if err = bind(src, dst, false); err != nil {
			return err
		}
	}
	if runtime.GOARCH == "amd64" {
		if err = os.Mkdir(root+"/usr/lib64", 0755); err != nil {
			return err
		}
		if err = bind("/usr/lib64", "/usr/lib64", false); err != nil {
			return err
		}
	}
	for dst, src := range map[string]string{
		"/etc/ssl/certs/ca-certificates.crt": "/etc/ssl/certs/ca-certificates.crt",
		"/ccplant":                           a[1],
		"/dev/null":                          "/dev/null",
		"/dev/zero":                          "/dev/zero",
		"/dev/random":                        "/dev/random",
		"/dev/urandom":                       "/dev/urandom",
	} {
		if err = os.WriteFile(root+dst, nil, 0600); err != nil {
			return err
		}
		if err = bind(src, dst, strings.HasPrefix(dst, "/dev/")); err != nil {
			return err
		}
	}
	if err = unix.Mount("proc", root+"/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "subset=pid,hidepid=2"); err != nil {
		return err
	}
	if _, err = os.Stat(root + "/proc/sys"); !os.IsNotExist(err) {
		return errors.New("proc subset unavailable")
	}
	if err = unix.Mount("devpts", root+"/dev/pts", "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620,max=128"); err != nil {
		return err
	}
	if err = os.Symlink("pts/ptmx", root+"/dev/ptmx"); err != nil {
		return err
	}
	if err = write(root+"/etc", "passwd", fmt.Sprintf("agent:x:%d:%d:agent:/session/home:/bin/sh\n", uid, uid)); err != nil {
		return err
	}
	if err = os.Chmod(root+"/etc/passwd", 0644); err != nil {
		return err
	}
	if err = unix.Sethostname([]byte("native")); err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	lo, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	lo.SetUint16(unix.IFF_UP)
	if err = unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, lo); err != nil {
		return err
	}
	if err = unix.Chroot(root); err != nil {
		return err
	}
	if err = os.Chdir("/session/workdir"); err != nil {
		return err
	}
	for k, v := range map[int]uint64{unix.RLIMIT_CORE: 0, unix.RLIMIT_NOFILE: 2048, unix.RLIMIT_FSIZE: 1 << 30, unix.RLIMIT_MEMLOCK: 0} {
		if err = unix.Setrlimit(k, &unix.Rlimit{Cur: v, Max: v}); err != nil {
			return err
		}
	}
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	for i := 0; i < 64; i++ {
		if err = unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(i), 0, 0, 0); err == unix.EINVAL {
			break
		} else if err != nil {
			return err
		}
	}
	if err = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	if err = syscall.Setgroups(nil); err != nil {
		return err
	}
	if err = syscall.Setgid(uid); err != nil {
		return err
	}
	if err = syscall.Setuid(uid); err != nil {
		return err
	}
	// Credential changes clear the parent-death signal. Arm it after the
	// final drop and verify the helper has not already disappeared.
	if err = unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return err
	}
	if n, err := unix.Poll([]unix.PollFd{{Fd: 7, Events: unix.POLLIN}}, 0); err != nil || n != 0 {
		return errors.New("launcher disconnected")
	}
	if err = unix.CloseRange(7, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return err
	}
	if err = restrict(); err != nil {
		return err
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/session/home",
		"TMPDIR=/session/tmp",
		"XDG_RUNTIME_DIR=/session/runtime",
		"AGENTAPI_NATIVE_SESSION_ROOT=/session",
		"AGENTAPI_BUILD_DIR=/session/build",
		"CCPLANT_BINARY_PATH=/ccplant",
		"AGENTAPI_SESSION_ID=" + a[4],
		"AGENTAPI_PORT=9000",
		"AGENTAPI_LOCAL_SOCKET=/session/runtime/agent.sock",
		"PROVISIONER_LOCAL_SOCKET=" + provisionerSocket,
		"PROVISIONER_PROXY_URL=http://127.0.0.1:9080",
		"PROVISIONER_TOKEN=" + string(token),
		"SESSION_CONTROL_TOKEN=" + string(token),
		"POD_NAME=" + a[4],
		"POD_NAMESPACE=native",
		"PROVISIONER_PRE_SCRIPT=true",
		"CCPLANT_ISOLATED=1",
	}
	return syscall.Exec("/ccplant", []string{"ccplant", "native-session-manager", "init-isolated"}, env)
}

func restrict() error {
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		arch = unix.AUDIT_ARCH_AARCH64
	} else if runtime.GOARCH != "amd64" {
		return errors.New("unsupported seccomp architecture")
	}
	var code []unix.SockFilter
	emit := func(op uint16, k uint32, t, f uint8) {
		code = append(code, unix.SockFilter{Code: op, K: k, Jt: t, Jf: f})
	}
	const load = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	const eq = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	const ret = unix.BPF_RET | unix.BPF_K
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	emit(load, 4, 0, 0)
	emit(eq, arch, 1, 0)
	emit(ret, unix.SECCOMP_RET_KILL_PROCESS, 0, 0)
	emit(load, 0, 0, 0)
	emit(unix.BPF_JMP|unix.BPF_JGE|unix.BPF_K, 0x40000000, 0, 1)
	emit(ret, deny, 0, 0)
	for _, nr := range []uint32{
		unix.SYS_UNSHARE,
		unix.SYS_SETNS,
		unix.SYS_MOUNT,
		unix.SYS_UMOUNT2,
		unix.SYS_BPF,
		unix.SYS_PERF_EVENT_OPEN,
		unix.SYS_PTRACE,
		unix.SYS_KEYCTL,
		unix.SYS_ADD_KEY,
		unix.SYS_REQUEST_KEY,
		unix.SYS_USERFAULTFD,
		unix.SYS_IO_URING_SETUP,
		unix.SYS_OPEN_BY_HANDLE_AT,
		unix.SYS_FANOTIFY_INIT,
		unix.SYS_KCMP,
		unix.SYS_PIDFD_GETFD,
		unix.SYS_PROCESS_VM_READV,
		unix.SYS_PROCESS_VM_WRITEV,
		unix.SYS_REBOOT,
		unix.SYS_SYSLOG,
		unix.SYS_QUOTACTL,
		unix.SYS_SECCOMP,
	} {
		emit(eq, nr, 0, 1)
		emit(ret, deny, 0, 0)
	}
	emit(eq, unix.SYS_CLONE3, 0, 1)
	emit(ret, unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS), 0, 0)
	emit(eq, unix.SYS_CLONE, 0, 3)
	emit(load, 16, 0, 0)
	emit(unix.BPF_JMP|unix.BPF_JSET|unix.BPF_K, unix.CLONE_NEWUSER|unix.CLONE_NEWNS|unix.CLONE_NEWPID|unix.CLONE_NEWNET|unix.CLONE_NEWUTS|unix.CLONE_NEWIPC|unix.CLONE_NEWCGROUP, 0, 1)
	emit(ret, deny, 0, 0)
	emit(eq, unix.SYS_SOCKET, 0, 5)
	emit(load, 16, 0, 0)
	emit(eq, unix.AF_UNIX, 3, 0)
	emit(eq, unix.AF_INET, 2, 0)
	emit(eq, unix.AF_INET6, 1, 0)
	emit(ret, deny, 0, 0)
	emit(ret, unix.SECCOMP_RET_ALLOW, 0, 0)
	prog := unix.SockFprog{Len: uint16(len(code)), Filter: &code[0]}
	return unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0)
}

// Audit the post-exec view before starting the first session-controlled
// process. In particular, a successful exec must not restore capabilities.
func verifyStage() error {
	groups, err := os.Getgroups()
	if err != nil || len(groups) != 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() || os.Getuid() != os.Getgid() {
		return errors.New("unexpected isolated credentials")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, field := range []string{
		"CapInh:\t0000000000000000",
		"CapPrm:\t0000000000000000",
		"CapEff:\t0000000000000000",
		"CapBnd:\t0000000000000000",
		"CapAmb:\t0000000000000000",
		"NoNewPrivs:\t1",
		"Seccomp:\t2",
	} {
		if !strings.Contains(string(status), "\n"+field+"\n") {
			return fmt.Errorf("missing isolation property %s", field)
		}
	}
	var fs unix.Statfs_t
	for _, path := range []string{"/ccplant", "/usr/bin", "/usr/lib", "/usr/local"} {
		if err = unix.Statfs(path, &fs); err != nil || fs.Flags&unix.ST_RDONLY == 0 {
			return fmt.Errorf("unprotected tool path %s", path)
		}
	}
	for _, path := range []string{"/tmp", "/session", "/dev/shm"} {
		if err = unix.Statfs(path, &fs); err != nil || fs.Type != unix.TMPFS_MAGIC {
			return fmt.Errorf("missing scratch mount %s", path)
		}
	}
	return nil
}
