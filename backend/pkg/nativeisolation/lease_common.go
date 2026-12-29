//go:build linux || darwin

package nativeisolation

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"
)

func dial(path string, r request) (*net.UnixConn, error) {
	c, err := net.DialTimeout(helperNetwork, path, 5*time.Second)
	if err != nil {
		return nil, err
	}
	u := c.(*net.UnixConn)
	_ = u.SetDeadline(time.Now().Add(20 * time.Second))
	if err = peer(u, 0); err == nil {
		b, _ := json.Marshal(r)
		_, err = u.Write(requestFrame(b))
	}
	if err != nil {
		_ = u.Close()
		return nil, err
	}
	return u, nil
}

// Check refuses adoption of a pool still leased by another daemon.
func Check(path string) error {
	if os.Geteuid() == 0 {
		return errors.New("isolated manager must run unprivileged")
	}
	c, err := dial(path, request{})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return expect(c, "idle")
}

func fileConn(fd int) (net.Conn, error) {
	f := os.NewFile(uintptr(fd), "channel")
	defer func() { _ = f.Close() }()
	return net.FileConn(f)
}

func Prepare(path, runner, token string, h http.Handler) (*Lease, error) {
	c, err := dial(path, request{runner, token})
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = c.Close()
		}
	}()
	fds, err := receiveChannels(c)
	if err != nil {
		return nil, err
	}
	gate := os.NewFile(uintptr(fds[2]), "launch")
	defer func() {
		if !ok {
			_ = gate.Close()
		}
	}()
	control, err := fileConn(fds[0])
	if err != nil {
		_ = unix.Close(fds[1])
		return nil, err
	}
	rt, err := fileConn(fds[1])
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	transport, err := channelClient(rt)
	if err != nil {
		_ = control.Close()
		_ = rt.Close()
		return nil, err
	}
	go serveChannel(control, h)
	ok = true
	return &Lease{gate: gate, Runtime: transport, Done: make(chan struct{}), socket: c, control: control, runtime: rt}, nil
}

// Commit is the only launch authorization. Serialize it with the durable delete fence.
func (l *Lease) Commit() error {
	if _, err := l.socket.Write(requestFrame([]byte("commit"))); err != nil {
		l.complete(err)
		return err
	}
	return nil
}

func (l *Lease) WaitStarted() error {
	status, err := readStatus(l.socket)
	if err == nil && status == "clean" {
		l.complete(nil)
		return errors.New("native startup failed; slot drained")
	}
	if err == nil && status != "started" {
		err = errors.New("invalid native start response")
	}
	if err != nil {
		l.complete(err)
		return err
	}
	_ = l.socket.SetDeadline(time.Time{})
	go func() { l.complete(expect(l.socket, "clean")) }()
	return nil
}

func (l *Lease) Start() error {
	if err := l.Commit(); err != nil {
		return err
	}
	return l.WaitStarted()
}

func (l *Lease) complete(err error) {
	l.once.Do(func() {
		l.gateMu.Lock()
		_ = l.gate.Close()
		l.gateMu.Unlock()
		_ = l.control.Close()
		_ = l.runtime.Close()
		_ = l.socket.Close()
		l.result = err
		close(l.Done)
	})
}

func (l *Lease) Abort() { l.complete(errors.New("native lease abandoned before commitment")) }

func (l *Lease) Stop() error {
	_ = l.control.Close()
	_ = l.runtime.Close()
	_ = l.socket.(*net.UnixConn).CloseWrite()
	select {
	case <-l.Done:
		return l.result
	case <-time.After(22 * time.Second):
		return errors.New("native cleanup not confirmed")
	}
}

// Revoke permanently closes admission. If an exec is already holding the
// fence, cut the lease immediately instead of letting a hostile lock holder
// stall unrelated sessions. Stop waits for kernel-confirmed teardown.
func (l *Lease) Revoke() {
	l.gateMu.Lock()
	defer l.gateMu.Unlock()
	if _, err := l.gate.WriteAt([]byte{0}, 0); err != nil || unix.Flock(int(l.gate.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		_ = l.socket.(*net.UnixConn).CloseWrite()
	}
}

// The standard library's HTTP/2 API takes a dial target or listener. These
// channels must use exactly one inherited socket, with no dial or retry path.
func channelClient(c net.Conn) (http.RoundTripper, error) {
	return (&http2.Transport{MaxHeaderListSize: 65536}).NewClientConn(c) //nolint:staticcheck // Pre-opened socketpair, see above.
}
func serveChannel(c net.Conn, h http.Handler) {
	(&http2.Server{MaxConcurrentStreams: 32}).ServeConn(c, &http2.ServeConnOpts{Handler: h}) //nolint:staticcheck // Pre-opened socketpair, see above.
}
