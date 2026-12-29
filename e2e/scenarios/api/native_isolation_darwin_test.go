//go:build e2e && darwin

package api_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const darwinWork = "/private/var/ccplant-e2e"
const darwinRun = "-test.run=^TestNativeIsolationDarwin$"

type darwinProbe struct {
	Marker, Root         string
	UID, GID, PID, Child int
}

func (p darwinProbe) dirs() []string {
	return []string{p.Root + "/home", p.Root + "/tmp", p.Root + "/workdir"}
}

func (p darwinProbe) check(peer *darwinProbe, address string) error {
	if _, ok := os.LookupEnv("NATIVE_MANAGER_CANARY"); ok {
		return errors.New("inherited manager environment")
	}
	for _, dir := range p.dirs() {
		for _, name := range []string{"owner", p.Marker} {
			b, err := os.ReadFile(dir + "/" + name)
			if err != nil || string(b) != p.Marker {
				return fmt.Errorf("lost own marker in %s", dir)
			}
		}
		for _, other := range []string{"alpha", "beta", "gamma"} {
			if other != p.Marker {
				if _, err := os.Stat(dir + "/" + other); !os.IsNotExist(err) {
					return fmt.Errorf("foreign marker in %s", dir)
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
		return fmt.Errorf("unexpected canary failure: %w", err)
	}
	if peer == nil {
		return nil
	}
	for _, dir := range peer.dirs() {
		if _, err := os.ReadFile(dir + "/" + peer.Marker); !os.IsPermission(err) {
			return fmt.Errorf("expected peer read denial in %s: %v", dir, err)
		}
		f, err := os.OpenFile(dir+"/owner", os.O_WRONLY, 0)
		if err == nil {
			f.Close()
		}
		if !os.IsPermission(err) {
			return fmt.Errorf("expected peer write denial in %s: %v", dir, err)
		}
	}
	for _, pid := range []int{peer.PID, peer.Child} {
		if pid <= 1 || unix.Kill(pid, 0) != unix.EPERM {
			return fmt.Errorf("expected signal denial for peer pid %d", pid)
		}
	}
	return nil
}

func serveDarwinProbe(t *testing.T, marker, address string) {
	p := darwinProbe{Marker: marker, UID: os.Getuid(), GID: os.Getgid(), PID: os.Getpid(), Root: os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")}
	cwd, err := os.Getwd()
	isolationCheck(t, err)
	dirs := p.dirs()
	socket := os.Getenv("AGENTAPI_LOCAL_SOCKET")
	if !filepath.IsAbs(p.Root) || os.Getenv("HOME") != dirs[0] || filepath.Clean(os.Getenv("TMPDIR")) != dirs[1] || cwd != dirs[2] || socket != p.Root+"/runtime/agent.sock" {
		t.Fatal("unexpected session paths")
	}
	for _, dir := range dirs {
		for _, name := range []string{"owner", marker} {
			f, err := os.OpenFile(dir+"/"+name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			isolationCheck(t, err)
			_, err = f.WriteString(marker)
			isolationCheck(t, err)
			isolationCheck(t, f.Close())
		}
	}
	child := exec.Command(os.Args[0], darwinRun, "--", "detached", marker)
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	isolationCheck(t, child.Start())
	p.Child = child.Process.Pid
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	awaitNative(t, ctx, "setsid child", func() bool { b, err := os.ReadFile(dirs[1] + "/ready"); return err == nil && string(b) == marker })
	listener, err := net.Listen("unix", socket)
	isolationCheck(t, err)
	isolationCheck(t, http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		challenge := r.URL.Query().Get("peer")
		var peer *darwinProbe
		if challenge != "" {
			data, err := hex.DecodeString(challenge)
			if err != nil || json.Unmarshal(data, &peer) != nil || peer == nil {
				http.Error(w, "invalid peer", 400)
				return
			}
		}
		result := darwinResult{Probe: p, Challenge: challenge}
		if err := p.check(peer, address); err != nil {
			result.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(result)
	})))
}

type darwinResult struct {
	Probe            darwinProbe
	Challenge, Error string
}

func darwinIdle(t *testing.T, uid int) bool {
	t.Helper()
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", uid)
	isolationCheck(t, err)
	return len(procs) == 0
}

func TestNativeIsolationDarwin(t *testing.T) {
	args := flag.Args()
	if os.Getuid() != 0 && len(args) >= 2 && strings.HasSuffix(os.Args[0], "/tools/bin/isoprobe") {
		if args[0] == "detached" {
			signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)
			isolationCheck(t, os.WriteFile(filepath.Join(os.TempDir(), "ready"), []byte(args[1]), 0600))
			time.Sleep(5 * time.Minute)
			return
		}
		serveDarwinProbe(t, args[0], args[1])
		return
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 || os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" || os.Getenv("E2E_NATIVE_DISPOSABLE") != "reserved-uid-gid" {
		t.Fatal("requires root on a disposable offline macOS machine with reserved UID/GID pairs")
	}
	manager := isolationUID(t, "E2E_NATIVE_MANAGER_UID")
	first := isolationUID(t, "E2E_NATIVE_FIRST_UID")
	if manager == first || manager == first+1 {
		t.Fatal("overlapping identities")
	}
	for _, uid := range []int{manager, first, first + 1} {
		if uid == 65534 {
			t.Fatal("reserved nobody identity")
		}
		for _, q := range [][2]string{{"user", "uid"}, {"group", "gid"}} {
			cmd := exec.Command("/usr/bin/dscacheutil", "-q", q[0], "-a", q[1], strconv.Itoa(uid))
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil || len(strings.TrimSpace(string(out))) != 0 {
				t.Fatalf("cannot confirm unmapped %s %d", q[0], uid)
			}
		}
		if !darwinIdle(t, uid) {
			t.Fatalf("reserved UID %d busy", uid)
		}
	}
	exe, err := os.Executable()
	isolationCheck(t, err)
	if exe != darwinWork+"/native.test" {
		t.Fatal("unexpected test executable path")
	}
	binary, helper := darwinWork+"/ccplant", darwinWork+"/native-helper"
	for _, path := range []string{exe, binary, helper} {
		for p := path; ; p = filepath.Dir(p) {
			fi, err := os.Lstat(p)
			isolationCheck(t, err)
			safe := fi.IsDir() && fi.Mode()&0022 == 0
			if p == path {
				safe = fi.Mode() == 0755
			}
			if !safe || fi.Sys().(*syscall.Stat_t).Uid != 0 {
				t.Fatalf("unsafe path %s", p)
			}
			if p == "/" {
				break
			}
		}
	}
	root, err := os.MkdirTemp(darwinWork, "r")
	isolationCheck(t, err)
	t.Cleanup(func() {
		// Never erase a quarantined slot or its recovery evidence.
		for _, uid := range []int{first, first + 1} {
			if _, err := os.Lstat(fmt.Sprintf("%s/native-%d", root, uid)); !os.IsNotExist(err) {
				t.Errorf("slot %d not drained, preserving recovery state", uid)
				return
			}
		}
		isolationCheck(t, os.RemoveAll(root))
	})
	isolationCheck(t, os.Chmod(root, 0755))
	tools, home := root+"/tools", root+"/manager"
	isolationCheck(t, os.MkdirAll(tools+"/bin", 0755))
	probe := tools + "/bin/isoprobe"
	isolationCheck(t, os.Link(exe, probe))
	isolationCheck(t, os.Mkdir(home, 0700))
	isolationCheck(t, os.Chown(home, manager, manager))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	api, address := startIsolationManager(t, ctx, root, home, helper, binary, tools, manager, first, func() {
		// Manager disconnect also releases leases whose create response was lost.
		drain, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		awaitNative(t, drain, "helper drain", func() bool {
			for _, uid := range []int{first, first + 1} {
				if _, err := os.Lstat(fmt.Sprintf("%s/native-%d", root, uid)); !os.IsNotExist(err) || !darwinIdle(t, uid) {
					return false
				}
			}
			return true
		})
	})
	runDarwinSessions(t, ctx, api, probe, address, root, first)
}

func runDarwinSessions(t *testing.T, ctx context.Context, api isolationAPI, probe, address, root string, first int) {
	type lease struct {
		id      string
		p       darwinProbe
		deleted bool
	}
	check := func(s, peer *lease) {
		t.Helper()
		challenge := ""
		if peer != nil {
			b, err := json.Marshal(peer.p)
			isolationCheck(t, err)
			challenge = hex.EncodeToString(b)
		}
		var result darwinResult
		awaitNative(t, ctx, "probe "+s.p.Marker, func() bool {
			b, err := api.call(ctx, "GET", "/"+s.id+"/status?peer="+challenge, nil, 200)
			if err != nil {
				return false
			}
			isolationCheck(t, json.Unmarshal(b, &result))
			return true
		})
		p := result.Probe
		if result.Error != "" || result.Challenge != challenge || p.Marker != s.p.Marker || p.UID != p.GID || p.UID < first || p.UID > first+1 || p.Root != fmt.Sprintf("%s/native-%d/work", root, p.UID) || s.p.PID != 0 && p != s.p {
			t.Fatalf("unexpected probe %+v: %s", p, result.Error)
		}
		for _, pid := range []int{p.PID, p.Child} {
			kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			isolationCheck(t, err)
			if pid <= 1 || int(kp.Eproc.Ucred.Uid) != p.UID || pid == p.Child && int(kp.Eproc.Ppid) != p.PID {
				t.Fatal("wrong process identity")
			}
		}
		sid, err := unix.Getsid(p.Child)
		isolationCheck(t, err)
		if sid != p.Child || p.PID == p.Child {
			t.Fatal("child not detached")
		}
		s.p = p
	}
	create := func(marker string) *lease {
		wrapper := fmt.Sprintf("exec %s %s -- %s %s {{ .Command }}", probe, darwinRun, marker, address)
		s := &lease{id: api.create(t, ctx, "native-same-owner", wrapper), p: darwinProbe{Marker: marker}}
		t.Cleanup(func() {
			if !s.deleted {
				cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if _, err := api.call(cleanup, "DELETE", sessions+"/"+s.id, nil, 204); err != nil {
					t.Error(err)
				}
			}
		})
		check(s, nil)
		return s
	}
	distinct := func(a, b *lease) {
		if a.id == b.id || a.p.UID == b.p.UID || a.p.Root == b.p.Root {
			t.Fatal("shared session identity or root")
		}
		check(a, b)
		check(b, a)
	}
	remove := func(s *lease) {
		check(s, nil)
		_, err := api.call(ctx, "DELETE", sessions+"/"+s.id, nil, 204)
		isolationCheck(t, err)
		s.deleted = true
		awaitNative(t, ctx, "slot cleanup "+s.p.Marker, func() bool {
			_, err := os.Lstat(s.p.Root)
			return os.IsNotExist(err) && unix.Kill(s.p.Child, 0) == unix.ESRCH && darwinIdle(t, s.p.UID)
		})
	}
	a, b := create("alpha"), create("beta")
	distinct(a, b)
	remove(a)
	check(b, nil)
	c := create("gamma")
	if c.id == a.id || c.p.UID != a.p.UID || c.p.Root != a.p.Root {
		t.Fatal("expected fresh allocation reusing A's UID")
	}
	distinct(b, c)
	remove(b)
	remove(c)
}
