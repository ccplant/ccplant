package nativeisolation

import (
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestNativeLeaseStartupFailureDrained(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	gate, err := os.CreateTemp(t.TempDir(), "gate")
	if err != nil {
		t.Fatal(err)
	}
	l := &Lease{gate: gate, socket: a, control: a, runtime: a, Done: make(chan struct{})}
	go func() { _, _ = b.Write([]byte("clean")) }()
	if err = l.WaitStarted(); err == nil {
		t.Fatal("failed launch reported running")
	}
	<-l.Done
	if l.result != nil {
		t.Fatal("confirmed cleanup lost")
	}
}
func TestNativeLeaseFence(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "gate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	reader, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if _, err = f.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	l := &Lease{gate: f}
	l.Revoke()
	if err = unix.Flock(int(reader.Fd()), unix.LOCK_SH|unix.LOCK_NB); err == nil {
		t.Fatal("revoked launch could acquire fence")
	}
	var state [1]byte
	if _, err = reader.ReadAt(state[:], 0); err != nil || state[0] != 0 {
		t.Fatal("launch revocation lost")
	}
}

func TestNativeSocketpairBeforeExec(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := fileConn(pair[0])
	if err != nil {
		t.Fatal(err)
	}
	b, err := fileConn(pair[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(); _ = b.Close() }()
	_ = a.SetDeadline(time.Now().Add(2 * time.Second))
	transport, err := channelClient(a)
	if err != nil {
		t.Fatal(err)
	}
	go serveChannel(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.URL.Path != "/status" {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(204)
	}))
	client := http.Client{Transport: transport, Timeout: 2 * time.Second}
	resp, err := client.Get("https://native-agent/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal(resp.Status)
	}
}
