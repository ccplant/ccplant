package nativeisolation

import (
	"errors"
	"io"
	"net"

	"golang.org/x/sys/unix"
)

const helperNetwork = "unix"

func requestFrame(b []byte) []byte          { return append(b, '\n') }
func readStatus(r net.Conn) (string, error) { return streamFrame(r, 32) }
func expect(r io.Reader, want string) error {
	s, err := streamFrame(r, 32)
	if err != nil {
		return err
	}
	if s != want {
		return errors.New("unexpected helper reply")
	}
	return nil
}

func peer(c *net.UnixConn, uid int) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Xucred
	var inner error
	if err = raw.Control(func(fd uintptr) { cred, inner = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED) }); err != nil {
		return err
	}
	if inner != nil || cred == nil || int(cred.Uid) != uid {
		return errors.New("unexpected helper peer")
	}
	return nil
}

func receiveChannels(c *net.UnixConn) ([]int, error) { return receiveStreamChannels(c) }
