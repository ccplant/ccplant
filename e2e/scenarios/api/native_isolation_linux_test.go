//go:build e2e && linux

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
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

const probePath = "/usr/local/bin/isoprobe"
const probeTest = "-test.run=^TestNativeIsolation$"

type isolationReport struct {
	UID        int
	Marker     string
	Device     uint64
	Namespaces map[string]string
	Error      string
}

func isolationNamespaces(t *testing.T) map[string]string {
	t.Helper()
	ns := map[string]string{}
	for _, name := range []string{"pid", "mnt", "net", "ipc", "uts", "cgroup"} {
		link, err := os.Readlink("/proc/self/ns/" + name)
		isolationCheck(t, err)
		ns[name] = link
	}
	return ns
}

// Run inside the real provisioner's command wrapper. Repeat all reads after
// both agents have written their files, and again after recycling a slot.
func serveIsolationProbe(t *testing.T, marker, address string) {
	report := isolationReport{UID: os.Getuid(), Marker: marker, Namespaces: isolationNamespaces(t)}
	dirs := []string{"/session/home", "/session/workdir", "/session/tmp", "/tmp"}
	for _, dir := range dirs {
		var fs unix.Statfs_t
		isolationCheck(t, unix.Statfs(dir, &fs))
		if fs.Type != unix.TMPFS_MAGIC {
			t.Fatalf("%s is not tmpfs", dir)
		}
		var st unix.Stat_t
		isolationCheck(t, unix.Stat(dir, &st))
		if dir == dirs[0] {
			report.Device = st.Dev
		}
		// Exclusive creation also detects stale data from a previous lease.
		f, err := os.OpenFile(dir+"/isolation-owner", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		isolationCheck(t, err)
		_, err = f.WriteString(marker)
		isolationCheck(t, err)
		isolationCheck(t, f.Close())
		isolationCheck(t, os.WriteFile(dir+"/marker-"+marker, []byte(marker), 0600))
	}
	child := exec.Command(probePath, probeTest, "--", "detached", marker)
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	isolationCheck(t, child.Start())
	listener, err := net.Listen("unix", os.Getenv("AGENTAPI_LOCAL_SOCKET"))
	isolationCheck(t, err)
	check := func() string {
		var mount unix.Statfs_t
		if unix.Statfs(probePath, &mount) != nil || mount.Flags&unix.ST_RDONLY == 0 {
			return "tools mount is not read-only"
		}
		status, err := os.ReadFile("/proc/self/status")
		if err != nil {
			return "cannot inspect privileges"
		}
		fields := map[string]string{}
		for line := range strings.SplitSeq(string(status), "\n") {
			name, value, _ := strings.Cut(line, ":")
			fields[name] = strings.TrimSpace(value)
		}
		if fields["NoNewPrivs"] != "1" || fields["Seccomp"] != "2" {
			return "missing no_new_privs or seccomp filter"
		}
		for _, key := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
			if fields[key] != "0000000000000000" {
				return "unexpected " + key
			}
		}

		if _, err := os.Stat("/session/tmp/child-ready"); err != nil {
			return "waiting for detached child"
		}
		initEnv, err := os.ReadFile("/proc/1/environ")
		if err == nil && bytes.Contains(initEnv, []byte("NATIVE_MANAGER_CANARY=")) {
			return "manager environment inherited by PID 1"
		}
		if _, ok := os.LookupEnv("NATIVE_MANAGER_CANARY"); ok {
			return "manager environment inherited"
		}
		for _, dir := range dirs {
			data, err := os.ReadFile(dir + "/isolation-owner")
			if err != nil || string(data) != marker {
				return "lost own marker in " + dir
			}
			for _, other := range []string{"alpha", "beta", "gamma"} {
				data, err = os.ReadFile(dir + "/marker-" + other)
				if other == marker {
					if err != nil || string(data) != marker {
						return "missing marker in " + dir
					}
				} else if !os.IsNotExist(err) {
					return "foreign marker visible in " + dir
				}
			}
		}
		conn, err := net.DialTimeout("tcp4", address, time.Second)
		if err == nil {
			conn.Close()
			return "host loopback reachable"
		}
		return ""
	}
	isolationCheck(t, http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := report
		result.Error = check()
		_ = json.NewEncoder(w).Encode(result)
	})))
}

// Move only this unit's test process to a leaf before enabling controllers.
// systemd collects the unit and its remaining cgroups even on test timeout.
func isolationCgroup(t *testing.T) string {
	b, err := os.ReadFile("/proc/self/cgroup")
	isolationCheck(t, err)
	name, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::/")
	if !ok || !strings.HasSuffix(name, ".service") || !strings.Contains(filepath.Base(name), "pr") || !filepath.IsLocal(name) {
		t.Fatal("expected dedicated transient PR service with Delegate=yes")
	}
	unit := filepath.Join("/sys/fs/cgroup", name)
	b, err = os.ReadFile(unit + "/cgroup.procs")
	isolationCheck(t, err)
	if strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Fatal("unit must contain only this test")
	}
	isolationCheck(t, os.Mkdir(unit+"/driver", 0755))
	isolationCheck(t, os.WriteFile(unit+"/driver/cgroup.procs", []byte("0"), 0600))
	isolationCheck(t, os.WriteFile(unit+"/cgroup.subtree_control", []byte("+cpu +memory +io +pids"), 0600))
	pool := unit + "/pool"
	isolationCheck(t, os.Mkdir(pool, 0755))
	return pool
}

func isolationPath(t *testing.T, path string) {
	if (!strings.HasPrefix(path, "/run/") && !strings.HasPrefix(path, "/var/lib/ccplant-pr-")) || filepath.Clean(path) != path {
		t.Fatalf("invalid preview path %q", path)
	}
	for p := path; p != "/"; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		isolationCheck(t, err)
		if info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode()&(os.ModeSymlink|0022) != 0 {
			t.Fatalf("unsafe path %s", p)
		}
	}
}

func TestNativeIsolation(t *testing.T) {
	args := flag.Args()
	if os.Getuid() != 0 && len(args) >= 2 && os.Args[0] == probePath {
		if args[0] == "detached" {
			signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)
			isolationCheck(t, os.WriteFile("/session/tmp/child-ready", nil, 0600))
			time.Sleep(4 * time.Minute)
			return
		}
		serveIsolationProbe(t, args[0], args[1])
		return
	}
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" || os.Geteuid() != 0 {
		t.Fatal("requires explicit live_session and root in a disposable PR unit")
	}
	work := os.Getenv("E2E_NATIVE_WORK_DIR")
	binary := os.Getenv("E2E_NATIVE_CCPLANT_BINARY")
	helper := os.Getenv("E2E_NATIVE_HELPER_BINARY")
	exe, err := os.Executable()
	isolationCheck(t, err)
	isolationPath(t, work)
	for _, p := range []string{binary, helper, exe} {
		isolationPath(t, p)
		if !strings.HasPrefix(p, work+"/") {
			t.Fatal("place all executables inside the PR work directory")
		}
	}
	manager := isolationUID(t, "E2E_NATIVE_MANAGER_UID")
	first := isolationUID(t, "E2E_NATIVE_FIRST_UID")
	if manager == first || manager == first+1 {
		t.Fatal("overlapping UIDs")
	}
	pool := isolationCgroup(t)
	root, err := os.MkdirTemp(work, "iso-")
	isolationCheck(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	isolationCheck(t, os.Chmod(root, 0755))
	tools := root + "/tools"
	isolationCheck(t, os.MkdirAll(tools+"/bin", 0755))
	isolationCheck(t, os.Link(exe, tools+"/bin/isoprobe"))
	home := root + "/manager"
	isolationCheck(t, os.Mkdir(home, 0700))
	isolationCheck(t, os.Chown(home, manager, manager))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	version := os.Getenv("E2E_NATIVE_EXPECTED_VERSION")
	isolationPath(t, work+"/health.json")
	healthData, err := os.ReadFile(work + "/health.json")
	isolationCheck(t, err)
	var health struct{ Status, Version string }
	isolationCheck(t, json.Unmarshal(healthData, &health))
	if version == "" || health.Status != "ok" || health.Version != version {
		t.Fatal("preview health or version mismatch")
	}
	versionCmd := exec.CommandContext(ctx, binary, "--version")
	versionCmd.Dir = home
	versionCmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home}
	versionCmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(manager), Gid: uint32(manager)}}
	out, err := versionCmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), " "+version) {
		t.Fatal("ccplant --version failed or mismatched")
	}
	api, address := startIsolationManager(t, ctx, root, home, helper, binary, tools, manager, first, nil, "--cgroup", pool)
	runIsolationSessions(t, ctx, api, pool, first, address)
}

func runIsolationSessions(t *testing.T, ctx context.Context, api isolationAPI, pool string, first int, address string) {
	host := isolationNamespaces(t)
	type lease struct {
		id, marker, group string
		childFD           int
		report            isolationReport
	}
	probe := func(id, marker string) isolationReport {
		t.Helper()
		var result isolationReport
		awaitNative(t, ctx, "probe "+marker, func() bool {
			b, err := api.call(ctx, "GET", "/"+id+"/status", nil, 200)
			if err != nil {
				return false
			}
			isolationCheck(t, json.Unmarshal(b, &result))
			return result.Error != "waiting for detached child"
		})
		if result.Error != "" || result.Marker != marker || result.UID < first || result.UID > first+1 {
			t.Fatalf("unexpected %s probe: %+v", marker, result)
		}
		for name, ns := range host {
			if result.Namespaces[name] == "" || result.Namespaces[name] == ns {
				t.Fatalf("%s shares host %s namespace", marker, name)
			}
		}
		return result
	}
	create := func(marker string) lease {
		t.Helper()
		wrapper := fmt.Sprintf("exec %s %s -- %s %s {{ .Command }}", probePath, probeTest, marker, address)
		start := time.Now()
		id := api.create(t, ctx, "native-"+marker, wrapper)
		r := probe(id, marker)
		group := pool + "/native-" + strconv.Itoa(r.UID)
		fd := detachedChild(t, group, marker)
		t.Cleanup(func() { unix.Close(fd) })
		mem, err := os.ReadFile(group + "/memory.current")
		isolationCheck(t, err)
		t.Logf("%s uid=%d ready=%s memory.current=%s", marker, r.UID, time.Since(start), strings.TrimSpace(string(mem)))
		return lease{id, marker, group, fd, r}
	}
	remove := func(s lease) {
		t.Helper()
		poll := []unix.PollFd{{Fd: int32(s.childFD), Events: unix.POLLIN}}
		exited := func() bool {
			n, err := unix.Poll(poll, 0)
			isolationCheck(t, err)
			return n == 1 && poll[0].Revents&unix.POLLIN != 0
		}
		if exited() {
			t.Fatalf("%s child exited before delete", s.marker)
		}
		start := time.Now()
		_, err := api.call(ctx, "DELETE", sessions+"/"+s.id, nil, 204)
		isolationCheck(t, err)
		awaitNative(t, ctx, "detached child exit and cgroup removal for "+s.marker, func() bool {
			_, err := os.Stat(s.group)
			return os.IsNotExist(err) && exited()
		})
		t.Logf("%s uid=%d deleted=%s", s.marker, s.report.UID, time.Since(start))
	}
	distinct := func(a, b lease) {
		t.Helper()
		if a.id == b.id || a.report.UID == b.report.UID || a.report.Device == b.report.Device {
			t.Fatalf("shared ID, UID or tmpfs: %+v %+v", a, b)
		}
		for name, ns := range a.report.Namespaces {
			if b.report.Namespaces[name] == ns {
				t.Fatalf("shared %s namespace", name)
			}
		}
		probe(a.id, a.marker)
		probe(b.id, b.marker)
	}
	a := create("alpha")
	b := create("beta")
	distinct(a, b)
	remove(a)
	c := create("gamma")
	if c.id == a.id || c.report.UID != a.report.UID {
		t.Fatal("expected fresh session reusing first UID")
	}
	distinct(b, c)
	remove(b)
	remove(c)
}

// Resolve the setsid child from the host side and pin its identity across
// deletion. A recycled numeric PID must not count as a surviving process.
func detachedChild(t *testing.T, group, marker string) int {
	t.Helper()
	data, err := os.ReadFile(group + "/cgroup.procs")
	isolationCheck(t, err)
	want := strings.Join([]string{probePath, probeTest, "--", "detached", marker, ""}, "\x00")
	for _, s := range strings.Fields(string(data)) {
		b, err := os.ReadFile("/proc/" + s + "/cmdline")
		if err != nil || string(b) != want {
			continue
		}
		pid, err := strconv.Atoi(s)
		isolationCheck(t, err)
		sid, err := unix.Getsid(pid)
		isolationCheck(t, err)
		if sid != pid {
			t.Fatal("child did not detach")
		}
		fd, err := unix.PidfdOpen(pid, 0)
		isolationCheck(t, err)
		return fd
	}
	t.Fatalf("no detached %s child in %s", marker, group)
	return -1
}
