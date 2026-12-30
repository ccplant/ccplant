//go:build e2e && linux

package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	if marker == "initial" || marker == "recreated" {
		for _, name := range []string{".agents/skills", ".memory"} {
			file := "/session/home/" + name + "/sample.txt"
			data, err := os.ReadFile(file)
			isolationCheck(t, err)
			want := "original"
			if marker == "recreated" {
				want = "updated"
			}
			if string(data) != want || os.Getenv("AGENTAPI_KEY") != "" {
				t.Fatal("unexpected storage or credentials")
			}
			if marker == "initial" {
				isolationCheck(t, os.WriteFile(file, []byte("updated"), 0600))
			}
		}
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
		if (marker == "initial" || marker == "recreated") && result.Error == "" {
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "stable"})
			return
		}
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
	parent := &isolationParent{t: t, files: map[string]string{"skills": "original", "notes": "original"}}
	server := httptest.NewServer(parent)
	t.Cleanup(server.Close)
	api, address := startIsolationManagerWithParent(t, ctx, root, home, helper, binary, tools, manager, first, nil, server.URL, "native-test", "--cgroup", pool)
	runIsolationSessions(t, ctx, api, pool, first, address)
	var previous string
	for _, marker := range []string{"initial", "recreated"} {
		t.Run("remote-allocation-"+marker, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			parent.mu.Lock()
			parent.wrapper = fmt.Sprintf("exec %s %s -- %s %s {{ .Command }}", probePath, probeTest, marker, address)
			parent.mu.Unlock()
			var runner string
			awaitNative(t, ctx, "runner acknowledgement, stable runtime, response frame and storage sync", func() bool {
				parent.mu.Lock()
				defer parent.mu.Unlock()
				if parent.failed {
					t.Fatal("remote allocation failed")
				}
				runner = parent.runner
				return parent.acked && parent.stable && parent.framed && parent.files["skills"] == "updated" && parent.files["notes"] == "updated"
			})
			if runner == previous {
				t.Fatal("reused deleted runner")
			}
			previous = runner
			_, err := api.call(ctx, "DELETE", sessions+"/"+runner, nil, 204)
			isolationCheck(t, err)
			parent.mu.Lock()
			parent.wrapper, parent.runner = "", ""
			parent.acked, parent.stable, parent.sent, parent.framed = false, false, false, false
			parent.mu.Unlock()
		})
	}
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

// Offer one slot only after the local isolation checks have released both UIDs.
// The real runner worker constructs parent_runtime from the allocation.
type isolationParent struct {
	files                               map[string]string
	t                                   *testing.T
	mu                                  sync.Mutex
	wrapper, runner                     string
	acked, failed, stable, sent, framed bool
}

func (p *isolationParent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const public = "public-session"
	const runtimeBase = "/internal/session-runtime/" + public
	const allocations = "/internal/session-runners/allocations/"
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reject := func() {
		p.t.Errorf("unexpected synthetic parent request %s %s", r.Method, r.URL.Path)
		p.failed = true
		w.WriteHeader(http.StatusForbidden)
	}
	if strings.HasPrefix(r.URL.Path, "/internal/session-runtime/") {
		q := r.URL.Query()
		if p.runner == "" || r.Header.Get("Authorization") != "Bearer synthetic-runtime" || q.Get("generation") != "7" ||
			(r.URL.Path != runtimeBase+"/status" && q.Get("instance_id") != p.runner) {
			reject()
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/storages/") {
		if r.Header.Get("Authorization") != "Bearer synthetic-storage" {
			reject()
			return
		}
		const base = "/storages/data/files"
		if r.Method == "GET" && r.URL.Path == base && r.URL.RawQuery == "include_deleted=true" {
			fmt.Fprint(w, `{"revision":1,"files":[]}`)
			return
		}
		for name, value := range p.files {
			if r.URL.Path != base+"/"+name+"/sample.txt" {
				continue
			}
			if r.Method == "GET" {
				fmt.Fprint(w, value)
				return
			}
			if r.Method == "PUT" {
				data, err := io.ReadAll(io.LimitReader(r.Body, 16))
				if err == nil && string(data) == "updated" {
					p.files[name] = "updated"
					w.WriteHeader(204)
					return
				}
			}
		}
		reject()
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /internal/session-managers/native-test/heartbeat":
		if p.wrapper != "" && p.runner == "" {
			fmt.Fprint(w, `{"pools":[{"pool":"linux","enabled":true,"max_runners":1}]}`)
		} else {
			fmt.Fprint(w, `{}`)
		}
	case "POST /internal/session-runners/register":
		var registration struct {
			ID string `json:"runner_id"`
		}
		if json.NewDecoder(r.Body).Decode(&registration) != nil || registration.ID == "" || registration.ID == public || p.runner != "" {
			reject()
			return
		}
		p.runner = registration.ID
		fmt.Fprint(w, `{"runner_token":"synthetic-runner"}`)
	case "GET " + allocations + "next":
		if p.runner == "" || r.Header.Get("X-Session-Runner-ID") != p.runner || r.Header.Get("Authorization") != "Bearer synthetic-runner" {
			reject()
			return
		}
		attachments := []map[string]any{}
		for name, data := range p.files {
			mount := "/home/agentapi/.memory"
			if name == "skills" {
				mount = "/home/agentapi/.agents/skills"
			}
			attachments = append(attachments, map[string]any{
				"kind": "object_snapshot", "storage_id": "data", "storage_path": name,
				"mount_path": mount, "revision": 1,
				"files": []map[string]any{{
					"path": "sample.txt", "mode": 0600, "digest": fmt.Sprintf("%x", sha256.Sum256([]byte(data))),
				}},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"allocation": map[string]any{
				"session_id": public, "runner_id": p.runner, "manager_id": "native-test", "generation": 7,
				"allocation_id": "allocation", "requirements": map[string]string{"native_isolation": "linux-v1"},
			},
			"lease_id": "lease", "runtime_token": "synthetic-runtime",
			"settings": map[string]any{
				"env":      map[string]string{"AGENTAPI_KEY": "synthetic-storage"},
				"storages": attachments,
				"session":  map[string]string{"id": public, "user_id": "native-remote", "agent_type": "pi"},
				"startup":  map[string]string{"command_wrapper_template": p.wrapper},
			},
		})
	case "POST " + allocations + public + "/ack":
		if r.Header.Get("X-Session-Runner-ID") != p.runner {
			reject()
			return
		}
		p.acked = true
		w.WriteHeader(http.StatusNoContent)
	case "POST " + allocations + public + "/fail":
		p.failed = true
		w.WriteHeader(http.StatusNoContent)
	case "POST " + runtimeBase + "/status":
		var body struct{ Status string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Status == "" {
			reject()
			return
		}
		p.stable = p.stable || body.Status == "stable"
		w.WriteHeader(http.StatusNoContent)
	case "GET " + runtimeBase + "/requests":
		if p.sent {
			p.mu.Unlock()
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
			p.mu.Lock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Cancellation produces a deterministic terminal frame even during startup.
		p.sent = true
		fmt.Fprint(w, `{"requests":[{"id":"cancel","stream_id":"1-0","cancel_request_id":"unused"}],"next_cursor":"1-0"}`)
	case "POST " + runtimeBase + "/frames":
		var body struct {
			Frames []struct {
				RequestID string `json:"request_id"`
				Status    int
				Done      bool
			}
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Frames) != 1 || body.Frames[0].RequestID != "cancel" || !body.Frames[0].Done || body.Frames[0].Status != http.StatusNoContent {
			reject()
			return
		}
		p.framed = true
		w.WriteHeader(http.StatusNoContent)
	default:
		if strings.HasPrefix(r.URL.Path, "/internal/session-runtime/") {
			reject()
			return
		}
		http.NotFound(w, r)
	}
}
