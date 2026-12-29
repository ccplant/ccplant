package nativeisolation

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func (p Policy) Serve() error {
	if err := p.validate(); err != nil {
		return err
	}
	if err := os.Mkdir(lockRoot, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := trustedPath(lockRoot); err != nil {
		return err
	}
	locks := aclPaths{}
	if err := locks.add(lockRoot); err != nil {
		return err
	}
	if err := p.addLockFiles(locks); err != nil {
		return err
	}
	if err := locks.check(); err != nil {
		return err
	}
	dir, err := os.Open(p.Directory)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	free := make(chan *macSlot, p.Slots)
	for i := range p.Slots {
		s, err := p.reserve(p.FirstUID + i)
		if err != nil {
			return err
		}
		defer func() { _ = s.lock.Close() }()
		free <- s
	}
	path := p.Directory + "/helper.sock"
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("unexpected helper socket path")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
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
			frame, err := streamFrame(c, 512)
			var req request
			if err != nil || json.Unmarshal([]byte(frame), &req) != nil {
				return
			}
			mu.Lock()
			if req == (request{}) {
				if len(active) == 0 && len(free) == p.Slots {
					_, _ = io.WriteString(c, "idle\n")
				}
				mu.Unlock()
				return
			}
			if !identifier.MatchString(req.Runner) || !identifier.MatchString(req.Token) || active[req.Runner] {
				mu.Unlock()
				return
			}
			var s *macSlot
			select {
			case s = <-free:
			default:
				mu.Unlock()
				return
			}
			active[req.Runner] = true
			mu.Unlock()
			defer func() { mu.Lock(); delete(active, req.Runner); mu.Unlock() }()
			if err = s.claim(); err != nil {
				log.Printf("quarantined %d: %v", s.uid, err)
				return
			}
			if err = p.launch(c, s, req); err != nil {
				log.Printf("native launch: %v", err)
			}
			if err = s.drain(); err != nil {
				log.Printf("quarantined %d: %v", s.uid, err)
				return
			}
			free <- s
			_, _ = io.WriteString(c, "clean\n")
		}()
	}
}

func darwinPair() ([2]int, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		for _, fd := range pair {
			unix.CloseOnExec(fd)
		}
	}
	return pair, err
}

func (p Policy) launch(c *net.UnixConn, s *macSlot, r request) error {
	if err := s.scratch(); err != nil {
		return err
	}
	cmd, err := darwinStageCommand(s.dir+"/work", p.Binary, p.Tools, s.uid, r.Runner)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(r.Token)
	var rights []int
	var files []*os.File
	closeFiles := func() {
		for _, f := range files {
			_ = f.Close()
		}
		files = nil
	}
	defer closeFiles()
	for range 2 {
		pair, err := darwinPair()
		if err != nil {
			return err
		}
		a, b := os.NewFile(uintptr(pair[0]), "manager"), os.NewFile(uintptr(pair[1]), "stage")
		files = append(files, a, b)
		rights = append(rights, pair[0])
		cmd.ExtraFiles = append(cmd.ExtraFiles, b)
	}
	gate, err := os.CreateTemp(s.dir, "launch-")
	if err != nil {
		return err
	}
	files = append(files, gate)
	if err = gate.Chmod(0400); err != nil {
		return err
	}
	if _, err = gate.WriteAt([]byte{1}, 0); err != nil {
		return err
	}
	reader, err := os.Open(gate.Name())
	if err != nil {
		return err
	}
	files = append(files, reader)
	if err = os.Remove(gate.Name()); err != nil {
		return err
	}
	rights = append(rights, int(gate.Fd()))
	anc := unix.UnixRights(rights...)
	if n, m, err := c.WriteMsgUnix([]byte("P"), anc, nil); err != nil || n != 1 || m != len(anc) {
		return errors.New("helper channel transfer failed")
	}
	if err = expect(c, "commit"); err != nil {
		return err
	}
	ready, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = ready.Close() }()
	files = append(files, w)
	cmd.ExtraFiles = append(cmd.ExtraFiles, w, reader)
	if err = cmd.Start(); err != nil {
		return err
	}
	closeFiles()
	exit := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exit) }()
	disconnect := make(chan struct{})
	go func() { _, _ = c.Read(make([]byte, 1)); close(disconnect) }()
	status := make(chan bool, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(ready, 6))
		status <- err == nil && string(b) == "ready"
	}()
	select {
	case ok := <-status:
		if !ok {
			return errors.New("stage readiness failed")
		}
	case <-exit:
		return errors.New("stage exited")
	case <-disconnect:
		return errors.New("manager disconnected")
	case <-time.After(10 * time.Second):
		return errors.New("stage readiness timeout")
	}
	if _, err = io.WriteString(c, "started\n"); err != nil {
		return err
	}
	_ = c.SetDeadline(time.Time{})
	select {
	case <-exit:
	case <-disconnect:
	}
	return nil
}
