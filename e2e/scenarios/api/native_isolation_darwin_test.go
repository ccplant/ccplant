//go:build e2e && darwin

package api_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/internal/isoprobe"
	"golang.org/x/sys/unix"
)

const darwinWork = "/private/var/ccplant-e2e"

func darwinIdle(t *testing.T, uid int) bool {
	t.Helper()
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", uid)
	isolationCheck(t, err)
	return len(procs) == 0
}

func TestNativeIsolationDarwin(t *testing.T) {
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
	probeSource := darwinWork + "/isoprobe"
	for _, path := range []string{exe, binary, helper, probeSource} {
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
	src, err := os.Open(probeSource)
	isolationCheck(t, err)
	dst, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		_ = src.Close()
		t.Fatal("cannot create probe executable")
	}
	_, copyErr := io.Copy(dst, src)
	isolationCheck(t, errors.Join(copyErr, dst.Close(), src.Close()))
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

type darwinStatusTransport struct {
	http.RoundTripper
	last int
}

func (d *darwinStatusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.RoundTripper.RoundTrip(req)
	if resp != nil {
		d.last = resp.StatusCode
	}
	return resp, err
}

type darwinSlotObservation struct {
	stage                       string
	control, provisioner, agent bool
}

func (o *darwinSlotObservation) observe(work string) {
	// Retain evidence across automatic cleanup. Never read scratch file contents.
	for _, step := range []string{"listening", "child-ready", "child-started", "spawned", "markers-ok", "paths-ok", "started"} {
		if o.stage == step {
			break
		}
		if fi, err := os.Lstat(work + "/tmp/probe-" + step); err == nil && fi.Mode().IsRegular() {
			o.stage = step
			break
		}
	}
	socket := func(name string) bool {
		fi, err := os.Lstat(work + "/runtime/" + name + ".sock")
		return err == nil && fi.Mode()&os.ModeSocket != 0
	}
	o.control = o.control || socket("control")
	o.provisioner = o.provisioner || socket("provisioner")
	o.agent = o.agent || socket("agent")
}

func runDarwinSessions(t *testing.T, ctx context.Context, api isolationAPI, probe, address, root string, first int) {
	type lease struct {
		id      string
		p       isoprobe.Probe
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
		var result isoprobe.Result
		probeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		poll := api
		status := &darwinStatusTransport{RoundTripper: api.client.Transport}
		poll.client.Transport = status
		var slots [2]darwinSlotObservation
		observe := func() {
			for i := range slots {
				slots[i].observe(fmt.Sprintf("%s/native-%d/work", root, first+i))
			}
		}
		defer func() {
			if t.Failed() {
				observe()
				t.Logf("last HTTP status=%d observed slots=%+v", status.last, slots)
			}
		}()
		awaitNative(t, probeCtx, "probe "+s.p.Marker, func() bool {
			observe()
			b, err := poll.call(probeCtx, "GET", "/"+s.id+"/status?peer="+challenge, nil, 200)
			if err != nil {
				return false
			}
			if json.Unmarshal(b, &result) != nil {
				t.Fatal("invalid probe response")
			}
			return true
		})
		p := result.Probe
		if result.Error != "" || result.Challenge != challenge || p.Marker != s.p.Marker || p.UID != p.GID || p.UID < first || p.UID > first+1 || p.Root != fmt.Sprintf("%s/native-%d/work", root, p.UID) || s.p.PID != 0 && p != s.p {
			t.Fatal("unexpected probe response or failed isolation check")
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
		wrapper := fmt.Sprintf("exec %s %s %s {{ .Command }}", probe, marker, address)
		s := &lease{id: api.create(t, ctx, "native-same-owner", wrapper), p: isoprobe.Probe{Marker: marker}}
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
