// Keep the sandboxed executable independent of the E2E test suite's initializers.
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ccplant/ccplant/e2e/internal/isoprobe"
	"golang.org/x/sys/unix"
)

func main() {
	args := os.Args[1:]
	if os.Getuid() == 0 || os.Geteuid() == 0 || len(args) < 2 || !strings.HasSuffix(os.Args[0], "/tools/bin/isoprobe") {
		os.Exit(2)
	}
	marker := args[0]
	if args[0] == "detached" {
		marker = args[1]
	}
	switch marker {
	case "alpha", "beta", "gamma":
	default:
		os.Exit(2)
	}
	if args[0] == "detached" {
		step("child-started")
		signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)
		must(os.WriteFile(filepath.Join(os.TempDir(), "ready"), []byte(marker), 0600))
		time.Sleep(5 * time.Minute)
		return
	}
	serve(marker, args[1])
}

func must(err error) {
	if err != nil {
		os.Exit(1)
	}
}

func probeDirs(p isoprobe.Probe) []string {
	return []string{p.Root + "/home", p.Root + "/tmp", p.Root + "/workdir"}
}

func check(p isoprobe.Probe, peer *isoprobe.Probe, address string) error {
	if _, ok := os.LookupEnv("NATIVE_MANAGER_CANARY"); ok {
		return errors.New("inherited manager environment")
	}
	for _, dir := range probeDirs(p) {
		for _, name := range []string{"owner", p.Marker} {
			b, err := os.ReadFile(dir + "/" + name)
			if err != nil || string(b) != p.Marker {
				return errors.New("lost own marker")
			}
		}
		for _, other := range []string{"alpha", "beta", "gamma"} {
			if other != p.Marker {
				if _, err := os.Stat(dir + "/" + other); !os.IsNotExist(err) {
					return errors.New("foreign marker")
				}
			}
		}
	}
	conn, err := net.DialTimeout("tcp4", address, time.Second)
	if err == nil {
		conn.Close()
		return errors.New("manager loopback reachable")
	}
	if !errors.Is(err, os.ErrPermission) {
		return errors.New("unexpected canary failure")
	}
	if peer == nil {
		return nil
	}
	for _, dir := range probeDirs(*peer) {
		if _, err := os.ReadFile(dir + "/" + peer.Marker); !os.IsPermission(err) {
			return errors.New("expected peer read denial")
		}
		f, err := os.OpenFile(dir+"/owner", os.O_WRONLY, 0)
		if err == nil {
			f.Close()
		}
		if !os.IsPermission(err) {
			return errors.New("expected peer write denial")
		}
	}
	for _, pid := range []int{peer.PID, peer.Child} {
		if pid <= 1 || unix.Kill(pid, 0) != unix.EPERM {
			return errors.New("expected signal denial for peer pid")
		}
	}
	return nil
}

func step(stage string) {
	path := filepath.Join(os.TempDir(), "probe-"+stage)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		os.Exit(1)
	}
}

func serve(marker, address string) {
	step("started")
	p := isoprobe.Probe{Marker: marker, UID: os.Getuid(), GID: os.Getgid(), PID: os.Getpid(), Root: os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")}
	cwd, err := os.Getwd()
	must(err)
	dirs := probeDirs(p)
	socket := os.Getenv("AGENTAPI_LOCAL_SOCKET")
	if !filepath.IsAbs(p.Root) || os.Getenv("HOME") != dirs[0] || filepath.Clean(os.Getenv("TMPDIR")) != dirs[1] || cwd != dirs[2] || socket != p.Root+"/runtime/agent.sock" {
		os.Exit(1)
	}
	step("paths-ok")
	for _, dir := range dirs {
		for _, name := range []string{"owner", marker} {
			f, err := os.OpenFile(dir+"/"+name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			must(err)
			_, err = f.WriteString(marker)
			must(err)
			must(f.Close())
		}
	}
	step("markers-ok")
	child := exec.Command(os.Args[0], "detached", marker)
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	must(child.Start())
	step("spawned")
	p.Child = child.Process.Pid
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(dirs[1] + "/ready")
		if err == nil && string(b) == marker {
			break
		}
		if time.Now().After(deadline) {
			os.Exit(1)
		}
		time.Sleep(50 * time.Millisecond)
	}
	step("child-ready")
	listener, err := net.Listen("unix", socket)
	must(err)
	step("listening")
	must(http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		challenge := r.URL.Query().Get("peer")
		var peer *isoprobe.Probe
		if challenge != "" {
			data, err := hex.DecodeString(challenge)
			if err != nil || json.Unmarshal(data, &peer) != nil || peer == nil {
				http.Error(w, "invalid peer", 400)
				return
			}
		}
		result := isoprobe.Result{Probe: p, Challenge: challenge}
		if err := check(p, peer, address); err != nil {
			result.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(result)
	})))
}
