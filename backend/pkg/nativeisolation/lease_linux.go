package nativeisolation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const helperNetwork = "unixpacket"
const provisionerSocket = "/tmp/ccplant/provisioner.sock"

func requestFrame(b []byte) []byte { return b }
func readStatus(r net.Conn) (string, error) {
	var packet [32]byte
	n, err := r.Read(packet[:])
	return string(packet[:n]), err
}
func receiveChannels(c *net.UnixConn) ([]int, error) {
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
	return fds, nil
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
	cmd := exec.Command("/ccplant", "agent-provisioner", "--isolated-launch", "--socket", provisionerSocket, "--settings-file", "")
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
