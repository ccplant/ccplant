package nativeisolation

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"
)

func dial(path string, r request) (*net.UnixConn, error) {
	c, err := net.DialTimeout("unixpacket", path, 5*time.Second)
	if err != nil {
		return nil, err
	}
	u := c.(*net.UnixConn)
	_ = u.SetDeadline(time.Now().Add(20 * time.Second))
	if err = peer(u, 0); err == nil {
		b, _ := json.Marshal(r)
		_, err = u.Write(b)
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
	data, anc := make([]byte, 32), make([]byte, unix.CmsgSpace(12))
	n, m, _, _, err := c.ReadMsgUnix(data, anc)
	if err != nil {
		return nil, err
	}
	msgs, err := unix.ParseSocketControlMessage(anc[:m])
	if err != nil || len(msgs) != 1 || string(data[:n]) != "prepared" {
		return nil, errors.New("native isolation pool unavailable")
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 3 {
		return nil, errors.New("invalid helper channels")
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
	if _, err := l.socket.Write([]byte("commit")); err != nil {
		l.complete(err)
		return err
	}
	return nil
}

func (l *Lease) WaitStarted() error {
	var packet [32]byte
	n, err := l.socket.Read(packet[:])
	if err == nil && string(packet[:n]) == "clean" {
		l.complete(nil)
		return errors.New("native startup failed; slot drained")
	}
	if err == nil && string(packet[:n]) != "started" {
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

// Init is the unprivileged PID 1. Local HTTP only exists on the isolated
// loopback interface. No host listener, filesystem socket or bearer is shared.
func Init() error {
	if os.Getpid() != 1 || os.Getuid() == 0 || os.Getenv("CCPLANT_ISOLATED") != "1" {
		return errors.New("requires isolated PID 1")
	}
	if err := verifyStage(); err != nil {
		return err
	}
	control, err := fileConn(3)
	if err != nil {
		return err
	}
	rt, err := fileConn(4)
	if err != nil {
		return err
	}
	ready := os.NewFile(5, "ready")
	unix.CloseOnExec(5)
	client, err := channelClient(control)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if strings.HasPrefix(os.Getenv("PROVISIONER_TOKEN"), "E_") {
		proxy, err := StartEgressProxy(ctx, &http.Client{Transport: client}, "https://manager")
		if err != nil {
			return err
		}
		for _, key := range []string{"HTTPS_PROXY", "https_proxy"} {
			if err = os.Setenv(key, proxy); err != nil {
				return err
			}
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:9080")
	if err != nil {
		return err
	}
	bridge := &httputil.ReverseProxy{Transport: client, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "https"
		p.Out.URL.Host = "manager"
		p.Out.Host = "manager"
	}}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == EgressPath {
			http.NotFound(w, r)
			return
		}
		bridge.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l); os.Exit(1) }()
	agent := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/session/runtime/agent.sock")
	}}
	proxy := &httputil.ReverseProxy{Transport: agent, FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) { p.Out.URL.Scheme = "http"; p.Out.URL.Host = "native-agent" }}
	go func() { serveChannel(rt, proxy); os.Exit(1) }()
	gate := os.NewFile(6, "launch")
	unix.CloseOnExec(6)
	cmd := exec.Command("/ccplant", "agent-provisioner", "--isolated-launch", "--port", "9001", "--settings-file", "")
	cmd.ExtraFiles = []*os.File{gate}
	if err = cmd.Start(); err != nil {
		return err
	}
	_ = gate.Close()
	if _, err = ready.WriteString("ready"); err != nil {
		return err
	}
	_ = ready.Close()
	for {
		pid, err := unix.Wait4(-1, nil, 0, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil || pid == cmd.Process.Pid {
			return err
		}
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
