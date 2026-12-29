//go:build linux || darwin

package nativeisolation

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStreamFrameBoundaries(t *testing.T) {
	r := strings.NewReader("started\nclean\nP")
	for _, want := range []string{"started", "clean"} {
		if got, err := streamFrame(r, 8); err != nil || got != want {
			t.Fatalf("frame %q: %v", got, err)
		}
	}
	if marker, err := r.ReadByte(); err != nil || marker != 'P' {
		t.Fatal("consumed rights marker")
	}
	for _, bad := range []string{"commit", "commit!!\n"} {
		if _, err := streamFrame(strings.NewReader(bad), 8); err == nil {
			t.Fatal("accepted incomplete or oversized frame")
		}
	}
}

func TestSlotIdentityConflicts(t *testing.T) {
	const u = 80001
	owned := slotProcess{42, u, u, u, true}
	other := slotProcess{43, 501, 501, 501, false}
	ids, err := targets(u, []slotProcess{other, owned})
	if err != nil || len(ids) != 1 || ids[0] != 42 {
		t.Fatal(ids, err)
	}
	for _, bad := range []slotProcess{{43, 501, u, u, false}, {43, u, 501, u, false}, {43, u, u, 501, false}, {43, 501, 501, u, false}, {43, 501, 501, 501, true}, {1, u, u, u, true}} {
		if ids, err := targets(u, []slotProcess{owned, bad}); err == nil || len(ids) != 0 {
			t.Fatalf("unsafe kill list %v", ids)
		}
	}
}

func TestSweepRequiresConsecutiveEmptySnapshots(t *testing.T) {
	snapshots := [][]int{{30}, nil, nil, {99}, nil, nil, nil}
	var killed []int
	err := sweepSlot(func() ([]int, error) {
		if len(snapshots) == 0 {
			t.Fatal("unexpected scan")
		}
		ids := snapshots[0]
		snapshots = snapshots[1:]
		return ids, nil
	}, func(ids []int) error { killed = append(killed, ids...); return nil }, time.Now().Add(time.Second), 0)
	if err != nil || len(snapshots) != 0 || len(killed) != 2 || killed[0] != 30 || killed[1] != 99 {
		t.Fatal(killed, err)
	}
}

func TestSweepQuarantinesOnUncertainty(t *testing.T) {
	failure := errors.New("uncertain")
	for _, op := range []string{"scan", "kill", "timeout"} {
		deadline := time.Now().Add(time.Second)
		if op == "timeout" {
			deadline = time.Now()
		}
		err := sweepSlot(func() ([]int, error) {
			if op == "scan" {
				return nil, failure
			}
			return []int{42}, nil
		}, func([]int) error {
			if op != "kill" {
				t.Fatal("unexpected kill")
			}
			return failure
		}, deadline, 0)
		if err == nil {
			t.Fatal("released after", op)
		}
	}
}

func TestStreamRightsAndStatus(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := fileConn(pair[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := fileConn(pair[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	_ = b.SetDeadline(time.Now().Add(2 * time.Second))
	gate, err := os.CreateTemp(t.TempDir(), "gate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	fd := int(gate.Fd())
	for _, count := range []int{2, 3} {
		rights := []int{fd, fd, fd}
		if _, _, err = a.(*net.UnixConn).WriteMsgUnix([]byte("P"), unix.UnixRights(rights[:count]...), nil); err != nil {
			t.Fatal(err)
		}
		if _, err = a.Write([]byte("started\nclean\n")); err != nil {
			t.Fatal(err)
		}
		fds, err := receiveStreamChannels(b.(*net.UnixConn))
		if (err == nil) != (count == 3) {
			t.Fatalf("rights %d: %v", count, err)
		}
		for _, f := range fds {
			flags, err := unix.FcntlInt(uintptr(f), unix.F_GETFD, 0)
			_ = unix.Close(f)
			if err != nil || flags&unix.FD_CLOEXEC == 0 {
				t.Fatal("received inheritable descriptor")
			}
		}
		for _, want := range []string{"started", "clean"} {
			if got, err := streamFrame(b, 32); err != nil || got != want {
				t.Fatal(got, err)
			}
		}
	}
}
