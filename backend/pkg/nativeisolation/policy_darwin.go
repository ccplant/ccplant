package nativeisolation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const lockRoot = "/private/var/ccplant-native-locks"

func (p Policy) validate() error {
	if os.Getuid() != 0 || os.Geteuid() != 0 || p.Manager <= 0 || p.Manager > 2147483647 || p.FirstUID < 10000 || p.FirstUID > 1000000000 || p.Slots < 1 || p.Slots > 256 {
		return errors.New("invalid root helper or pool")
	}
	for _, v := range []int{p.Manager, 65534} {
		if v >= p.FirstUID && v < p.FirstUID+p.Slots {
			return errors.New("overlapping reserved identity")
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	paths := aclPaths{}
	for _, path := range []string{exe, p.Directory, p.Binary, p.Tools, p.Tools + "/bin"} {
		if err = paths.add(path); err != nil {
			return err
		}
		if err = trustedPath(path); err != nil {
			return err
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if path == exe || path == p.Binary {
			if !fi.Mode().IsRegular() || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || fi.Mode().Perm()&0111 == 0 {
				return errors.New("invalid helper or binary")
			}
		} else if !fi.IsDir() {
			return errors.New("expected directory")
		}
		if path == p.Directory && fi.Mode().Perm() != 0755 {
			return errors.New("helper directory must be 0755")
		}
	}
	if !strings.HasPrefix(p.Directory, "/private/var/") || p.Directory == lockRoot {
		return errors.New("invalid runtime directory")
	}
	self, err := os.Stat(exe)
	if err != nil {
		return err
	}
	if err = filepath.Walk(p.Tools, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || os.SameFile(self, fi) {
			return errors.New("unsafe tool")
		}
		if err := paths.add(path); err != nil {
			return err
		}
		return trustedPath(path)
	}); err != nil {
		return err
	}
	if err = paths.check(); err != nil {
		return err
	}
	uid := p.FirstUID + p.Slots - 1
	_, err = parseMacStage([]string{p.slotPath(uid) + "/work", p.Binary, p.Tools, strconv.Itoa(uid), "check"})
	return err
}

func (p Policy) slotPath(uid int) string {
	return filepath.Join(p.Directory, "native-"+strconv.Itoa(uid))
}

func checkUnmapped(uid int) error {
	for _, q := range [][2]string{{"user", "uid"}, {"group", "gid"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(ctx, "/usr/bin/dscacheutil", "-q", q[0], "-a", q[1], strconv.Itoa(uid))
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || len(strings.TrimSpace(string(out))) != 0 {
			return fmt.Errorf("cannot confirm unmapped %s %d", q[0], uid)
		}
	}
	return nil
}

func slotPIDs(uid int) ([]int, error) {
	ps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	var entries []slotProcess
	self := false
	for _, v := range ps {
		r, u := v.Eproc.Pcred, v.Eproc.Ucred
		pid := int(v.Proc.P_pid)
		if pid == os.Getpid() && r.P_ruid == 0 && u.Uid == 0 {
			self = true
		}
		group := int(r.P_rgid) == uid || int(r.P_svgid) == uid
		for i, g := range u.Groups {
			if i < int(u.Ngroups) && int(g) == uid {
				group = true
			}
		}
		entries = append(entries, slotProcess{pid, int(r.P_ruid), int(u.Uid), int(r.P_svuid), group})
	}
	if !self {
		return nil, errors.New("incomplete process table")
	}
	return targets(uid, entries)
}

// Reap runs with no privileged credentials. Kernel signal permission checks
// remain authoritative if a PID is recycled after the root process snapshot.
func Reap(args []string) error {
	uid := os.Getuid()
	if uid < 10000 || os.Geteuid() != uid || os.Getgid() != uid || os.Getegid() != uid || len(args) == 0 {
		return errors.New("invalid reaper credentials")
	}
	for _, arg := range args {
		pid, err := strconv.Atoi(arg)
		if err != nil || pid <= 1 {
			return errors.New("invalid reaper target")
		}
		if err = unix.Kill(pid, unix.SIGKILL); err != nil && err != unix.ESRCH {
			return err
		}
	}
	return nil
}

func reapIDs(uid int, ids []int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"reap"}
	for _, pid := range ids {
		args = append(args, strconv.Itoa(pid))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(uid), Groups: []uint32{uint32(uid)}}}
	return cmd.Run()
}

type macSlot struct {
	uid         int
	dir, record string
	lock        *os.File
}

// The global lock inode is permanent. A separate synced record binds a
// potentially live identity to this directory even after a helper crash.
func (p Policy) reserve(uid int) (*macSlot, error) {
	base := filepath.Join(lockRoot, strconv.Itoa(uid))
	f, err := os.OpenFile(base, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	s := &macSlot{uid, p.slotPath(uid), base + ".owner", f}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
		err = s.recover()
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return s, nil
}

func (s *macSlot) recover() error {
	b, err := os.ReadFile(s.record)
	if err == nil {
		if string(b) != s.dir {
			return errors.New("reserved UID belongs to another directory")
		}
		return s.drain()
	}
	if !os.IsNotExist(err) {
		return err
	}
	return s.available()
}

func (s *macSlot) available() error {
	if _, err := os.Lstat(s.dir); !os.IsNotExist(err) {
		return errors.New("unowned scratch directory")
	}
	if err := checkUnmapped(s.uid); err != nil {
		return err
	}
	ids, err := slotPIDs(s.uid)
	if err != nil {
		return err
	}
	if len(ids) != 0 {
		return errors.New("reserved UID in use")
	}
	return nil
}

func syncRecords() error {
	f, err := os.Open(lockRoot)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

func (s *macSlot) claim() error {
	if err := s.available(); err != nil {
		return err
	}
	f, err := os.OpenFile(s.record, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err = f.WriteString(s.dir); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return syncRecords()
}

func (s *macSlot) drain() error {
	if err := checkUnmapped(s.uid); err != nil {
		return err
	}
	if err := sweepSlot(func() ([]int, error) { return slotPIDs(s.uid) }, func(ids []int) error {
		if err := checkUnmapped(s.uid); err != nil {
			return err
		}
		return reapIDs(s.uid, ids)
	}, time.Now().Add(12*time.Second), 50*time.Millisecond); err != nil {
		return err
	}
	if err := checkUnmapped(s.uid); err != nil {
		return err
	}
	if err := os.RemoveAll(s.dir); err != nil {
		return err
	}
	if err := os.Remove(s.record); err != nil {
		return err
	}
	return syncRecords()
}

func (s *macSlot) scratch() error {
	root := s.dir + "/work"
	for _, d := range []string{s.dir, root} {
		if err := os.Mkdir(d, 0700); err != nil {
			return err
		}
		if err := os.Chown(d, 0, s.uid); err != nil {
			return err
		}
		if err := os.Chmod(d, 0710); err != nil {
			return err
		}
	}
	for _, name := range macDirs {
		d := filepath.Join(root, name)
		if err := os.Mkdir(d, 0700); err != nil {
			return err
		}
		if err := os.Chown(d, s.uid, s.uid); err != nil {
			return err
		}
	}
	return nil
}

// Check existing lock and crash records before opening them for recovery.
// Newly created files inherit from the checked, root-controlled directory.
func (p Policy) addLockFiles(paths aclPaths) error {
	for i := range p.Slots {
		base := filepath.Join(lockRoot, strconv.Itoa(p.FirstUID+i))
		for _, path := range []string{base, base + ".owner"} {
			fi, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || !fi.Mode().IsRegular() || trustedPath(path) != nil {
				return errACL
			}
			if err = paths.add(path); err != nil {
				return err
			}
		}
	}
	return nil
}
