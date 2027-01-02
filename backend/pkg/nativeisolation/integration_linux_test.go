package nativeisolation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Compile with go test -c. The same test executable serves as the fixed
// synthetic workload. No shell commands, network services or accounts needed.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "stage":
			if err := Stage(os.Args[2:]); err != nil {
				_, _ = os.NewFile(5, "ready").WriteString(err.Error())
				os.Exit(1)
			}
		case "native-session-manager":
			if err := Init(); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "agent-provisioner":
			if os.Getuid() == 0 || os.Getenv("CCPLANT_ISOLATED") != "1" || os.Getppid() != 1 {
				os.Exit(1)
			}
			if err := fixture(); err != nil {
				os.Exit(1)
			}
		case "detached":
			time.Sleep(time.Minute)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func fixture() error {
	runner := os.Getenv("AGENTAPI_SESSION_ID")
	const socket = "/tmp/ccplant/provisioner.sock"
	want := []string{"--isolated-launch", "--socket", socket, "--settings-file", ""}
	if !slices.Equal(os.Args[2:], want) || os.Getenv("PROVISIONER_LOCAL_SOCKET") != socket {
		return errors.New("inconsistent provisioner socket configuration")
	}
	// Keep both sessions bound at the same path while the manager probes them.
	if err := os.MkdirAll("/tmp/ccplant", 0700); err != nil {
		return err
	}
	provisioner, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = provisioner.Close() }()
	if os.Getuid() == 0 || os.Getenv("CANARY") != "" || os.Getenv("PROVISIONER_UPSTREAM_AUTH_TOKEN") != "" {
		return errors.New("inherited authority")
	}
	b, err := os.ReadFile("/proc/self/status")
	if err != nil || !strings.Contains(string(b), "NoNewPrivs:\t1") || !strings.Contains(string(b), "Seccomp:\t2") {
		return errors.New("missing confinement")
	}
	if err = unix.Unshare(unix.CLONE_NEWUSER); err == nil {
		return errors.New("user namespace escape")
	}
	if _, err = os.Stat("/proc/sys"); !os.IsNotExist(err) {
		return errors.New("global proc visible")
	}
	if _, err = os.Stat("/etc/shadow"); !os.IsNotExist(err) {
		return errors.New("host files visible")
	}
	if _, err = net.Listen("tcp4", "127.0.0.1:17001"); err != nil {
		return err
	}
	if c, err := net.DialTimeout("udp4", "192.0.2.1:80", time.Second); err == nil {
		_ = c.Close()
		return errors.New("unexpected route")
	}
	f, err := os.OpenFile("/tmp/marker", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(runner); err != nil {
		return err
	}
	_ = f.Close()
	sub := exec.Command("/ccplant", "detached")
	sub.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = sub.Start(); err != nil {
		return err
	}
	req, err := http.NewRequest("POST", os.Getenv("PROVISIONER_PROXY_URL")+"/fixture", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("PROVISIONER_TOKEN"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 {
		return errors.New("control failed")
	}
	l, err := net.Listen("unix", os.Getenv("AGENTAPI_LOCAL_SOCKET"))
	if err != nil {
		return err
	}
	return http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := os.ReadFile("/tmp/marker")
		_, _ = fmt.Fprintf(w, "%s:%d", data, os.Getuid())
	}))
}

func TestNativeIsolationHost(t *testing.T) {
	switch os.Getenv("NATIVE_TEST_ROLE") {
	case "helper":
		dir := os.Getenv("NATIVE_TEST_DIR")
		uid, _ := strconv.Atoi(os.Getenv("NATIVE_TEST_UID"))
		p := Policy{Directory: dir, Cgroup: os.Getenv("NATIVE_TEST_GROUP"), Binary: os.Args[0], Tools: dir + "/tools", Manager: uid - 1, FirstUID: uid, Slots: 2}
		t.Fatal(p.Serve())
	case "manager":
		runFixtureManager(t)
		return
	}
	if os.Getenv("NATIVE_TEST_UID") == "" {
		t.Skip("requires disposable delegated systemd unit; see deploy/native/isolation.md")
	}
	first, err := strconv.Atoi(os.Getenv("NATIVE_TEST_UID"))
	if err != nil || first <= 10000 || first > 1000000000 || os.Getuid() != 0 {
		t.Fatal("invalid test identity")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = trustedPath(binary); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(string(data))
	if !regexp.MustCompile("^0::/system.slice/ccplant-native-test-[a-z0-9]+[.]service$").MatchString(path) {
		t.Fatal("run only in a fresh ccplant-native-test-<id>.service")
	}
	unit := "/sys/fs/cgroup" + strings.TrimPrefix(path, "0::")
	data, err = os.ReadFile(unit + "/cgroup.procs")
	if err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(os.Getpid()) {
		t.Fatal("test requires its own delegated cgroup")
	}
	dir, err := os.MkdirTemp("/run", "native-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	}()
	if err = os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dir+"/tools", 0755); err != nil {
		t.Fatal(err)
	}
	pool := unit + "/pool"
	if err = os.Mkdir(unit+"/driver", 0755); err != nil {
		t.Fatal(err)
	}
	if err = write(unit+"/driver", "cgroup.procs", "0"); err != nil {
		t.Fatal(err)
	}
	if err = write(unit, "cgroup.subtree_control", "+cpu +memory +io +pids"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(pool, 0755); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for i := range 2 {
			slot := pool + "/native-" + strconv.Itoa(first+i)
			if _, err := os.Stat(slot); err == nil {
				if err = drain(slot); err != nil {
					t.Error(err)
				}
			}
		}
		if err := os.Remove(pool); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	child := func(role string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestNativeIsolationHost$", "-test.v")
		cmd.Env = []string{"NATIVE_TEST_ROLE=" + role, "NATIVE_TEST_UID=" + strconv.Itoa(first), "NATIVE_TEST_GROUP=" + pool, "NATIVE_TEST_DIR=" + dir, "CANARY=manager"}
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd
	}
	helper := child("helper")
	if err = helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = helper.Process.Kill(); _ = helper.Wait() }()
	for range 2 {
		manager := child("manager")
		manager.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(first - 1), Gid: uint32(first - 1)}}
		if err = manager.Run(); err != nil {
			t.Fatal(err)
		}
		// The manager deliberately abandoned the last lease. Require teardown
		// before starting the next manager, including the setsid descendant.
		waitFixture(t, func() bool {
			entries, err := os.ReadDir(pool)
			if err != nil {
				return false
			}
			for _, e := range entries {
				if e.IsDir() {
					return false
				}
			}
			return true
		})
	}
}

func waitFixture(t *testing.T, f func() bool) {
	t.Helper()
	for range 160 {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("fixture readiness or cleanup deadline exceeded")
}
func runFixtureManager(t *testing.T) {
	path := os.Getenv("NATIVE_TEST_DIR") + "/helper.sock"
	waitFixture(t, func() bool { return Check(path) == nil })
	first, _ := strconv.Atoi(os.Getenv("NATIVE_TEST_UID"))
	open := func(name string) *Lease {
		l, err := Prepare(path, name, "test-"+name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/fixture" || r.Header.Get("Authorization") != "Bearer test-"+name {
				w.WriteHeader(403)
				return
			}
			w.WriteHeader(204)
		}))
		if err != nil {
			t.Fatal(err)
		}
		if err = l.Start(); err != nil {
			t.Fatal(err)
		}
		return l
	}
	verify := func(l *Lease, name string, uid int) {
		waitFixture(t, func() bool {
			client := http.Client{Transport: l.Runtime, Timeout: time.Second}
			resp, err := client.Get("https://agent/status")
			if err != nil {
				return false
			}
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(resp.Body)
			return err == nil && string(b) == name+":"+strconv.Itoa(uid)
		})
	}
	a := open("alpha")
	verify(a, "alpha", first)
	b := open("beta")
	verify(b, "beta", first+1)
	if c, err := Prepare(path, "exhausted", "unused", http.NotFoundHandler()); err == nil {
		c.Abort()
		t.Fatal("pool overcommitted")
	}
	a.Revoke()
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	verify(b, "beta", first+1)
	c := open("gamma")
	verify(c, "gamma", first)
	if err := b.Stop(); err != nil {
		t.Fatal(err)
	}
}
