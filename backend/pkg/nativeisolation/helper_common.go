//go:build linux || darwin

package nativeisolation

import (
	"errors"
	"io"
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Avoid buffering past a frame boundary: the next byte may carry SCM_RIGHTS.
func streamFrame(r io.Reader, limit int) (string, error) {
	buf := make([]byte, limit)
	for i := range buf {
		if _, err := io.ReadFull(r, buf[i:i+1]); err != nil {
			return "", err
		}
		if buf[i] == '\n' {
			return string(buf[:i]), nil
		}
	}
	return "", errors.New("oversized native frame")
}

// Never signal mixed identities or reuse a slot after an ambiguous scan.
type slotProcess struct {
	pid, real, effective, saved int
	groupMatch                  bool
}

func targets(uid int, procs []slotProcess) ([]int, error) {
	var ids []int
	for _, p := range procs {
		if p.real != uid && p.effective != uid && p.saved != uid && !p.groupMatch {
			continue
		}
		if p.pid <= 1 || p.real != uid || p.effective != uid || p.saved != uid {
			return nil, errors.New("conflicting reserved identity")
		}
		ids = append(ids, p.pid)
	}
	return ids, nil
}

func sweepSlot(scan func() ([]int, error), kill func([]int) error, deadline time.Time, pause time.Duration) error {
	empty := 0
	for time.Now().Before(deadline) {
		ids, err := scan()
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			empty++
			if empty == 3 {
				return nil
			}
		} else {
			empty = 0
			if err = kill(ids); err != nil {
				return err
			}
		}
		time.Sleep(pause)
	}
	return errors.New("reserved identity still active")
}

// Receive exactly one marker byte with rights. Darwin has no MSG_CMSG_CLOEXEC.
// Hold ForkLock only during a nonblocking recvmsg and descriptor setup.
func receiveStreamChannels(c *net.UnixConn) ([]int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fds []int
	var inner error
	err = raw.Read(func(fd uintptr) bool {
		syscall.ForkLock.RLock()
		defer syscall.ForkLock.RUnlock()
		var marker [1]byte
		anc := make([]byte, unix.CmsgSpace(12))
		n, m, flags, _, e := unix.Recvmsg(int(fd), marker[:], anc, unix.MSG_DONTWAIT)
		if e == unix.EAGAIN || e == unix.EINTR {
			return false
		}
		if e != nil {
			inner = e
			return true
		}
		msgs, e := unix.ParseSocketControlMessage(anc[:m])
		for i := range msgs {
			rights, parseErr := unix.ParseUnixRights(&msgs[i])
			if parseErr != nil {
				inner = parseErr
				continue
			}
			for _, f := range rights {
				unix.CloseOnExec(f)
			}
			fds = append(fds, rights...)
		}
		if e != nil || len(msgs) != 1 || len(fds) != 3 || flags&unix.MSG_CTRUNC != 0 || n != 1 || marker[0] != 'P' {
			inner = errors.New("native isolation pool unavailable")
		}
		return true
	})
	if err == nil {
		err = inner
	}
	if err != nil {
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
		return nil, err
	}
	return fds, nil
}
