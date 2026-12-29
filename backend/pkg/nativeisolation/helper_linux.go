// Package nativeisolation implements the fixed native launcher protocol.
// The helper never takes an executable, path, UID or environment from a client.
package nativeisolation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type Policy struct {
	Directory, Cgroup, Binary, Tools string
	Manager, FirstUID, Slots         int
}

type request struct{ Runner, Token string }

var identifier = regexp.MustCompile("^[a-zA-Z0-9_-]{1,96}$")

func peer(c *net.UnixConn, uid int) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var inner error
	if err = raw.Control(func(fd uintptr) { cred, inner = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return err
	}
	if inner != nil || int(cred.Uid) != uid {
		return errors.New("unexpected native isolation peer")
	}
	return nil
}

func write(dir, name, value string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(value), 0600)
}

// Only remove a slot after the kernel confirms that every descendant is gone.
// An ambiguous failure leaves the directory in place, quarantining the UID.
func drain(dir string) error {
	if err := write(dir, "cgroup.kill", "1"); err != nil {
		return err
	}
	for range 500 {
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "populated 0\n") {
			return os.Remove(dir)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("native cgroup still populated")
}

func (p Policy) slot(i int) string {
	return filepath.Join(p.Cgroup, "native-"+strconv.Itoa(p.FirstUID+i))
}
func (p Policy) Serve() error {
	if os.Geteuid() != 0 || p.Manager <= 0 || p.FirstUID < 10000 || p.FirstUID > 1000000000 || p.Slots < 1 || p.Slots > 256 || p.Manager >= p.FirstUID && p.Manager < p.FirstUID+p.Slots {
		return errors.New("invalid helper identity or pool")
	}
	for _, path := range []string{p.Directory, p.Cgroup, p.Binary, p.Tools} {
		if err := trustedPath(path); err != nil {
			return err
		}
	}
	var fs unix.Statfs_t
	if unix.Statfs(p.Cgroup, &fs) != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("requires a dedicated cgroup v2 subtree")
	}
	lock, err := os.Open(p.Cgroup)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	// Abstract sockets disappear automatically on exit and reserve each UID
	// across helpers using different cgroup subtrees in the host netns.
	for i := range p.Slots {
		addr := &net.UnixAddr{Name: "@ccplant-native-uid-" + strconv.Itoa(p.FirstUID+i), Net: "unixpacket"}
		reservation, err := net.ListenUnix("unixpacket", addr)
		if err != nil {
			return fmt.Errorf("reserve isolation identity: %w", err)
		}
		defer func() { _ = reservation.Close() }()
	}
	if err = write(p.Cgroup, "cgroup.subtree_control", "+cpu +memory +pids +io"); err != nil {
		return err
	}
	entries, err := os.ReadDir(p.Cgroup)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(p.Cgroup, e.Name())
		known := false
		for i := range p.Slots {
			if p.slot(i) == dir {
				known = true
			}
		}
		if !known {
			return fmt.Errorf("unexpected cgroup %s", dir)
		}
		if err = drain(dir); err != nil {
			return err
		}
	}
	if err = p.checkIDs(); err != nil {
		return err
	}
	if err = os.Mkdir(p.Directory+"/root", 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err = trustedPath(p.Directory + "/root"); err != nil {
		return err
	}
	path := filepath.Join(p.Directory, "helper.sock")
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	if err = os.Chown(path, p.Manager, -1); err != nil {
		return err
	}
	var mu sync.Mutex
	active := map[string]bool{}
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return err
		}
		go func() {
			defer func() { _ = c.Close() }()
			if peer(c, p.Manager) != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(15 * time.Second))
			var req request
			b := make([]byte, 512)
			n, err := c.Read(b)
			if err != nil || n == len(b) || json.Unmarshal(b[:n], &req) != nil {
				return
			}
			mu.Lock()
			if req == (request{}) {
				if len(active) == 0 {
					_, _ = c.Write([]byte("idle"))
				}
				mu.Unlock()
				return
			}
			if !identifier.MatchString(req.Runner) || !identifier.MatchString(req.Token) || active[req.Runner] {
				mu.Unlock()
				return
			}
			active[req.Runner] = true
			mu.Unlock()
			defer func() { mu.Lock(); delete(active, req.Runner); mu.Unlock() }()
			for i := range p.Slots {
				dir := p.slot(i)
				if err := os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
					continue
				} else if err != nil {
					log.Print(err)
					return
				}
				err := p.launch(c, dir, p.FirstUID+i, req)
				if err != nil {
					log.Printf("native launch: %v", err)
				}
				if err = drain(dir); err != nil {
					log.Printf("quarantined %s: %v", dir, err)
					return
				}
				_, _ = c.Write([]byte("clean"))
				return
			}
		}()
	}
}

func (p Policy) launch(c *net.UnixConn, dir string, uid int, r request) error {
	for key, val := range map[string]string{
		"memory.max":       "2147483648",
		"memory.swap.max":  "0",
		"memory.oom.group": "1",
		"pids.max":         "256",
		"cpu.max":          "100000 100000",
		"io.weight":        "default 50",
	} {
		if err := write(dir, key, val); err != nil {
			return err
		}
	}
	cg, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = cg.Close() }()
	cmd := exec.Command("/proc/self/exe", "stage", p.Directory, p.Binary, p.Tools, strconv.Itoa(uid), r.Runner)
	cmd.Stdin = strings.NewReader(r.Token)
	cmd.Env = []string{"GOMAXPROCS=2"}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		UseCgroupFD: true,
		CgroupFD:    int(cg.Fd()),
		Cloneflags:  unix.CLONE_NEWPID | unix.CLONE_NEWNS | unix.CLONE_NEWNET | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP,
	}
	var rights []int
	var channels []*os.File
	for range 2 {
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		for _, fd := range pair {
			f := os.NewFile(uintptr(fd), "channel")
			defer func() { _ = f.Close() }()
			channels = append(channels, f)
			if fd == pair[0] {
				rights = append(rights, fd)
			} else {
				cmd.ExtraFiles = append(cmd.ExtraFiles, f)
			}
		}
	}
	fd, err := unix.MemfdCreate("launch", unix.MFD_CLOEXEC)
	if err != nil {
		return err
	}
	gate := os.NewFile(uintptr(fd), "launch")
	defer func() { _ = gate.Close() }()
	if err = gate.Chmod(0400); err != nil {
		return err
	}
	if _, err = gate.WriteAt([]byte{1}, 0); err != nil {
		return err
	}
	reader, err := os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	rights = append(rights, fd)
	if _, _, err = c.WriteMsgUnix([]byte("prepared"), unix.UnixRights(rights...), nil); err != nil {
		return err
	}
	if err = expect(c, "commit"); err != nil {
		return err
	}
	ready, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = ready.Close() }()
	defer func() { _ = w.Close() }()
	// A pipe closes the fork-to-prctl race. PR_SET_PDEATHSIG follows the
	// creating thread, so retain it until this lease is finished.
	death, watch, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = death.Close() }()
	defer func() { _ = watch.Close() }()
	cmd.ExtraFiles = append(cmd.ExtraFiles, w, reader, death)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = cmd.Start(); err != nil {
		return err
	}
	_ = death.Close()
	for _, f := range channels {
		_ = f.Close()
	}
	_ = gate.Close()
	_ = reader.Close()
	_ = w.Close()
	defer func() { _ = cmd.Process.Kill(); go func() { _ = cmd.Wait() }() }()
	_ = ready.SetReadDeadline(time.Now().Add(10 * time.Second))
	var status [256]byte
	n, err := ready.Read(status[:])
	if err != nil {
		return fmt.Errorf("stage readiness: %w", err)
	}
	if string(status[:n]) != "ready" {
		return fmt.Errorf("stage failed: %q", status[:n])
	}
	if _, err = c.Write([]byte("started")); err != nil {
		return err
	}
	_ = c.SetDeadline(time.Time{})
	done := make(chan struct{})
	go func() { _, _ = c.Read(make([]byte, 1)); close(done) }()
	// PID 1 exit destroys the namespace. Also stop on manager disconnect.
	exited := make(chan struct{})
	go func() {
		var info unix.Siginfo
		for unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil) == unix.EINTR {
		}
		close(exited)
	}()
	select {
	case <-done:
	case <-exited:
	}
	return nil
}

func expect(r io.Reader, want string) error {
	buf := make([]byte, 32)
	n, err := r.Read(buf)
	if err != nil {
		return err
	}
	if string(buf[:n]) != want {
		return fmt.Errorf("native helper did not confirm %s", want)
	}
	return nil
}
